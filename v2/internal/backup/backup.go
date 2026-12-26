// Package backup creates and restores complete, self-verifying local Vault
// backups. A backup is a directory with one SQLite snapshot, only the immutable
// blobs referenced by that snapshot, and a bounded versioned manifest.
package backup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

const (
	FormatVersion         = 1
	manifestFileName      = "manifest.json"
	databasePath          = "data/" + store.DatabaseFileName
	vaultLockFileName     = ".mindweaver.lock"
	maxManifestBytes      = 16 << 20
	maxArtifactBytes      = int64(1 << 40)
	maxBackupBytes        = int64(8 << 40)
	maxBackupArtifacts    = 40_000
	maxManifestJSONDepth  = 64
	maxManifestJSONTokens = 2_000_000
	directoryReadBatch    = 128
	maxExactTreeEntries   = 120_000
	maxExactTreeDepth     = 128
	maxCleanupDepth       = 128
	copyBufferBytes       = 128 << 10
	stagingPrefix         = ".mindweaver-backup-"
	restorePrefix         = ".mindweaver-restore-"
)

var (
	ErrCleanupIdentityLost = errors.New("backup: cleanup target identity lost")
	ErrCleanupResidual     = errors.New("backup: cleanup retained staging residue")
	ErrFilesystemBoundary  = errors.New("backup: unsupported filesystem boundary")
	// ErrUnsupportedPlatform means the requested operation needs a filesystem
	// mutation guarantee that is qualified only on the Windows Tier-1 runtime.
	ErrUnsupportedPlatform = errors.New("backup: operation is unsupported on this platform")
	ErrActiveVaultOverlap  = errors.New("backup: destination overlaps the active Vault")
	ErrRestoreOverlap      = errors.New("backup: restore destination overlaps its backup source")
)

// Coordinator owns the live resources needed to create a consistent backup.
type Coordinator struct {
	mu          sync.RWMutex
	database    *store.Store
	blobs       *blob.Store
	activeVault *retainedDirectory
	now         func() time.Time
}

// New constructs a concrete Vault backup coordinator.
func New(database *store.Store, blobs *blob.Store, activeVaultRoot string) (*Coordinator, error) {
	if database == nil {
		return nil, errors.New("backup: nil database")
	}
	if blobs == nil {
		return nil, errors.New("backup: nil blob store")
	}
	active, err := openRetainedDirectory(activeVaultRoot)
	if err != nil {
		return nil, fmt.Errorf("backup: retain active Vault identity: %w", err)
	}
	return &Coordinator{
		database: database, blobs: blobs,
		activeVault: active, now: time.Now,
	}, nil
}

// Close releases the retained active-Vault identity capability. It waits for
// in-flight Create or Restore operations and must be called by the owner.
func (c *Coordinator) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeVault == nil {
		return nil
	}
	active := c.activeVault
	c.activeVault = nil
	return active.Close()
}

// Create publishes a new backup directory. destination and its parent are
// never overwritten. Blob deletion is pinned from before the SQLite snapshot
// until every snapshot-referenced object has been copied and verified.
func (c *Coordinator) Create(ctx context.Context, destination string) (result Manifest, resultErr error) {
	return c.create(ctx, destination, publicationHooks{})
}

// ValidateCreateDestination performs the same retained-parent, fixed-local,
// and active-Vault overlap checks used by Create without writing anything.
// The destination may already exist so a caller can separately verify a
// publication whose response was lost. Create always repeats every check on
// its own retained capability before its first write.
func (c *Coordinator) ValidateCreateDestination(ctx context.Context, destination string) (resultErr error) {
	if c == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	if ctx == nil {
		return errors.New("backup: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := newDestination(destination)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, wrapBackupError(target.parent.Close(), "backup: close destination parent"))
	}()
	if err := validateRestoreDestinationParent(target.parent); err != nil {
		return classifyRestoreDestinationValidation(err)
	}
	return c.rejectActiveVaultOverlap(target)
}

func (c *Coordinator) create(
	ctx context.Context,
	destination string,
	hooks publicationHooks,
) (result Manifest, resultErr error) {
	if c == nil {
		return Manifest{}, errors.New("backup: coordinator is not initialized")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.database == nil || c.blobs == nil || c.now == nil ||
		c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return Manifest{}, errors.New("backup: coordinator is not initialized")
	}
	if ctx == nil {
		return Manifest{}, errors.New("backup: nil context")
	}
	if err := ensureStagingCleanupSupported(); err != nil {
		return Manifest{}, err
	}
	target, err := newDestination(destination)
	if err != nil {
		return Manifest{}, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, wrapBackupError(target.parent.Close(), "backup: close destination parent"))
	}()
	validateDestination := validateRestoreDestinationParent
	if hooks.validateCreateDestination != nil {
		validateDestination = hooks.validateCreateDestination
	}
	if err := validateDestination(target.parent); err != nil {
		return Manifest{}, classifyRestoreDestinationValidation(err)
	}
	if err := c.rejectActiveVaultOverlap(target); err != nil {
		return Manifest{}, err
	}
	if hooks.afterOverlapCheck != nil {
		if err := hooks.afterOverlapCheck(target); err != nil {
			return Manifest{}, fmt.Errorf("backup: overlap check hook: %w", err)
		}
	}
	if err := ensureDestinationAbsent(target); err != nil {
		return Manifest{}, err
	}
	pin, err := c.blobs.PinObjectsContext(ctx)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: pin immutable objects: %w", err)
	}
	defer pin.Release()

	staging, err := createStagingDirectory(target.parent, stagingPrefix, target.finalName)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: create staging directory: %w", err)
	}
	publicationConsumed := false
	defer func() {
		if resultErr != nil && staging.receiptName != "" && !publicationConsumed {
			resultErr = errors.Join(resultErr, ErrCleanupResidual)
		}
	}()
	defer func() { resultErr = errors.Join(resultErr, closeResidueLease(staging)) }()
	defer func() { resultErr = errors.Join(resultErr, closeStagingCreationWitness(staging)) }()
	defer func() { resultErr = errors.Join(resultErr, staging.directory.Close()) }()
	if err := staging.directory.root.MkdirAll("data", 0o700); err != nil {
		return Manifest{}, fmt.Errorf("backup: create data directory: %w", err)
	}

	if err := staging.directory.verifyPath(); err != nil {
		return Manifest{}, fmt.Errorf("backup: staging directory changed before snapshot: %w", err)
	}
	snapshotPath := filepath.Join(staging.directory.path, filepath.FromSlash(databasePath))
	if err := c.database.BackupSnapshot(ctx, snapshotPath); err != nil {
		return Manifest{}, fmt.Errorf("backup: snapshot database: %w", err)
	}
	initializedSnapshot, err := store.Open(ctx, snapshotPath, store.Options{})
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: open database snapshot: %w", err)
	}
	if err := initializedSnapshot.Close(); err != nil {
		return Manifest{}, fmt.Errorf("backup: stabilize database snapshot: %w", err)
	}
	if err := removeSQLiteSidecarsRoot(staging.directory, databasePath); err != nil {
		return Manifest{}, fmt.Errorf("backup: remove snapshot sidecars: %w", err)
	}
	var version int
	var references []string
	databaseArtifact, err := freezeQualifiedDatabaseArtifact(
		ctx,
		staging.directory,
		func() error {
			snapshot, err := store.Open(ctx, snapshotPath, store.Options{})
			if err != nil {
				return fmt.Errorf("open stabilized database snapshot: %w", err)
			}
			var versionErr, referencesErr error
			version, versionErr = snapshot.SchemaVersion(ctx)
			references, referencesErr = snapshot.ReferencedBlobIDs(ctx, maxBackupArtifacts-1)
			integrityErr := snapshot.IntegrityCheck(ctx)
			canonicalErr := snapshot.CanonicalConsistencyCheck(ctx)
			closeErr := snapshot.Close()
			if err := errors.Join(versionErr, referencesErr, integrityErr, canonicalErr, closeErr); err != nil {
				return err
			}
			return removeSQLiteSidecarsRoot(staging.directory, databasePath)
		},
		hooks.afterCreateQualificationBeforeCommitment,
	)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: verify and commit database snapshot: %w", err)
	}
	if databaseArtifact.Size > maxBackupBytes {
		return Manifest{}, fmt.Errorf("backup: aggregate bytes exceed limit %d before blob copy", maxBackupBytes)
	}
	aggregateBytes := databaseArtifact.Size

	manifest := Manifest{
		FormatVersion:       FormatVersion,
		SchemaVersion:       version,
		CreatedAtUnixMicros: c.now().UTC().UnixMicro(),
		Database:            databaseArtifact,
		Blobs:               make([]Artifact, 0, len(references)),
	}
	for _, rawID := range references {
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		if len(manifest.Blobs) >= maxBackupArtifacts-1 {
			return Manifest{}, fmt.Errorf("backup: artifact count exceeds limit %d during copy", maxBackupArtifacts)
		}
		id, err := blob.ParseID(rawID)
		if err != nil {
			return Manifest{}, fmt.Errorf("backup: snapshot contains invalid blob reference: %w", err)
		}
		relative := blobArtifactPath(id)
		if err := staging.directory.root.MkdirAll(filepath.Dir(filepath.FromSlash(relative)), 0o700); err != nil {
			return Manifest{}, fmt.Errorf("backup: create blob directory: %w", err)
		}
		source, err := c.blobs.Open(id)
		if err != nil {
			return Manifest{}, fmt.Errorf("backup: open referenced blob %s: %w", id, err)
		}
		artifact, copyErr := copyOpenedBlob(
			ctx, source, staging.directory, relative, id, maxBackupBytes-aggregateBytes,
		)
		closeErr := source.Close()
		if err := errors.Join(copyErr, closeErr); err != nil {
			return Manifest{}, fmt.Errorf("backup: copy referenced blob %s: %w", id, err)
		}
		if artifact.Size > maxBackupBytes-aggregateBytes {
			return Manifest{}, fmt.Errorf("backup: aggregate bytes exceed limit %d during copy", maxBackupBytes)
		}
		aggregateBytes += artifact.Size
		manifest.Blobs = append(manifest.Blobs, artifact)
	}
	if err := validateManifest(manifest); err != nil {
		return Manifest{}, fmt.Errorf("backup: validate generated manifest: %w", err)
	}
	if err := writeManifestRoot(staging.directory, manifestFileName, manifest); err != nil {
		return Manifest{}, err
	}
	committedManifest := cloneManifest(manifest)
	if err := verifyBackupPublicationRoot(ctx, staging.directory, committedManifest); err != nil {
		return Manifest{}, fmt.Errorf("backup: verify staged backup: %w", err)
	}
	if err := syncBackupTreeDirectoriesRoot(ctx, staging.directory, committedManifest); err != nil {
		return Manifest{}, fmt.Errorf("backup: sync staged backup directories: %w", err)
	}
	if err := target.parent.verifyPath(); err != nil {
		return Manifest{}, fmt.Errorf("backup: destination parent changed before publication: %w", err)
	}
	publication, publishErr := publishPreparedDirectory(
		ctx,
		staging,
		target,
		func(ctx context.Context, published *retainedDirectory) error {
			return verifyBackupPublicationRoot(ctx, published, committedManifest)
		},
		hooks,
	)
	publicationConsumed = publication.stagingConsumed
	if publishErr != nil {
		return Manifest{}, fmt.Errorf("backup: publish backup directory: %w", publishErr)
	}
	return manifest, nil
}

func wrapBackupError(err error, message string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", message, err)
}
