package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
)

type restoredVaultCommitment struct {
	schemaVersion int
	database      Artifact
	blobs         []Artifact
}

// Restore verifies a backup without modifying it, builds a new Vault under a
// generated sibling directory, verifies the restored database and exact blob
// reachability, and only then atomically renames it to destinationVault. It
// never merges into or overwrites an existing Vault, and refuses every target
// that overlaps the Coordinator's active Vault identity.
func (c *Coordinator) Restore(ctx context.Context, backupDirectory, destinationVault string) (resultErr error) {
	return c.restore(ctx, backupDirectory, destinationVault, publicationHooks{})
}

func (c *Coordinator) restore(
	ctx context.Context,
	backupDirectory, destinationVault string,
	hooks publicationHooks,
) (resultErr error) {
	if c == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.database == nil || c.blobs == nil ||
		c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	if err := ensureStagingCleanupSupported(); err != nil {
		return err
	}
	target, err := newDestination(destinationVault)
	if err != nil {
		return fmt.Errorf("backup: restore destination: %w", err)
	}
	defer func() {
		resultErr = errors.Join(resultErr, wrapBackupError(target.parent.Close(), "backup: close restore destination parent"))
	}()
	return restoreToTarget(ctx, backupDirectory, target, nil, hooks, c.rejectActiveVaultOverlap)
}

type restoreDestinationGuard func(*destinationTarget) error

func restoreToTarget(
	ctx context.Context,
	backupDirectory string,
	target *destinationTarget,
	summary *Summary,
	hooks publicationHooks,
	destinationGuard restoreDestinationGuard,
) (resultErr error) {
	if ctx == nil {
		return failOperation(FailureInvalid, errors.New("backup: nil context"))
	}
	if err := ensureStagingCleanupSupported(); err != nil {
		return err
	}
	if target == nil || target.parent == nil || target.parent.root == nil || target.finalName == "" {
		return failOperation(FailureInvalid, errors.New("backup: restore destination capability is unavailable"))
	}
	validateDestination := validateRestoreDestinationParent
	if hooks.validateRestoreDestination != nil {
		validateDestination = hooks.validateRestoreDestination
	}
	if err := validateDestination(target.parent); err != nil {
		return classifyRestoreDestinationValidation(err)
	}
	if destinationGuard != nil {
		if err := destinationGuard(target); err != nil {
			return failOperation(FailureInvalid, err)
		}
	}
	if hooks.afterOverlapCheck != nil {
		if err := hooks.afterOverlapCheck(target); err != nil {
			return fmt.Errorf("backup: restore overlap check hook: %w", err)
		}
	}
	backupRoot, err := openRetainedDirectory(backupDirectory)
	if err != nil {
		return failOperation(FailureInvalid, fmt.Errorf("backup: open backup: %w", err))
	}
	defer func() {
		resultErr = errors.Join(resultErr, wrapBackupError(backupRoot.Close(), "backup: close backup root"))
	}()
	if err := rejectRestoreDestinationOverlap(backupRoot, target); err != nil {
		return failOperation(FailureInvalid, fmt.Errorf("backup: restore destination overlap: %w", err))
	}
	if err := ensureDestinationAbsent(target); err != nil {
		return failOperation(FailureInvalid, fmt.Errorf("backup: restore destination: %w", err))
	}
	manifest, err := readManifestRoot(ctx, backupRoot, manifestFileName)
	if err != nil {
		return failOperation(FailureCorrupt, err)
	}
	if err := verifyBackupTreeRoot(ctx, backupRoot, manifest); err != nil {
		return failOperation(FailureCorrupt, fmt.Errorf("backup: backup verification failed: %w", err))
	}
	if summary != nil {
		totalBytes, err := manifestAggregateBytes(manifest)
		if err != nil {
			return failOperation(FailureCorrupt, err)
		}
		*summary = Summary{
			SchemaVersion:     manifest.SchemaVersion,
			ArtifactCount:     len(manifest.Blobs) + 1,
			BlobCount:         len(manifest.Blobs),
			VerifiedBytes:     totalBytes,
			DatabaseBytes:     manifest.Database.Size,
			ReferencedBlobIDs: len(manifest.Blobs),
		}
	}

	staging, err := createStagingDirectory(target.parent, restorePrefix, target.finalName)
	if err != nil {
		return failOperation(FailureInternal, fmt.Errorf("backup: create restore staging directory: %w", err))
	}
	publicationConsumed := false
	defer func() {
		if resultErr != nil && staging.receiptName != "" && !publicationConsumed {
			resultErr = errors.Join(classifyPrincipalOperationError(resultErr), ErrCleanupResidual)
		}
	}()
	defer func() { resultErr = errors.Join(resultErr, closeResidueLease(staging)) }()
	defer func() { resultErr = errors.Join(resultErr, closeStagingCreationWitness(staging)) }()
	defer func() { resultErr = errors.Join(resultErr, staging.directory.Close()) }()
	if err := staging.directory.verifyPath(); err != nil {
		return fmt.Errorf("backup: restore staging directory changed before Vault open: %w", err)
	}
	ownedVault, err := vault.Open(staging.directory.path)
	if err != nil {
		return fmt.Errorf("backup: open restore Vault: %w", err)
	}
	vaultOpen := true
	defer func() {
		if vaultOpen {
			resultErr = errors.Join(resultErr, wrapBackupError(ownedVault.Close(), "backup: close failed restore Vault"))
		}
	}()
	paths := ownedVault.Paths()

	databaseDestination := filepath.Join(paths.Data, store.DatabaseFileName)
	if err := copyVerifiedArtifact(ctx, backupRoot, manifest.Database, databaseDestination); err != nil {
		return fmt.Errorf("backup: restore database: %w", err)
	}
	actualSchemaVersion, err := store.InspectSchemaVersion(ctx, databaseDestination)
	if err != nil {
		return fmt.Errorf("backup: inspect restored schema: %w", err)
	}
	if actualSchemaVersion != manifest.SchemaVersion {
		return fmt.Errorf("backup: manifest schema version %d differs from database version %d", manifest.SchemaVersion, actualSchemaVersion)
	}
	restoredBlobs, err := blob.OpenStore(paths.Blobs)
	if err != nil {
		return fmt.Errorf("backup: open restored blob store: %w", err)
	}
	for _, artifact := range manifest.Blobs {
		id, err := blob.ParseID(artifact.BlobID)
		if err != nil {
			return fmt.Errorf("backup: restore invalid blob ID: %w", err)
		}
		source, sourceInfo, err := openRootRegularFile(backupRoot, artifact.Path)
		if err != nil {
			return fmt.Errorf("backup: open blob artifact: %w", err)
		}
		imported, importErr := restoredBlobs.Import(ctx, source, artifact.Size)
		stableErr := verifyOpenedRootFile(backupRoot, artifact.Path, source, sourceInfo)
		closeErr := source.Close()
		if err := errors.Join(importErr, stableErr, closeErr); err != nil {
			return fmt.Errorf("backup: import restored blob %s: %w", id, err)
		}
		if imported.ID != id || imported.Size != artifact.Size {
			return fmt.Errorf("backup: restored blob %s identity mismatch", id)
		}
	}
	if err := verifyExactTreeRoot(ctx, backupRoot, manifest); err != nil {
		return fmt.Errorf("backup: source tree changed while restoring: %w", err)
	}

	restoredDatabase, err := store.Open(ctx, databaseDestination, store.Options{})
	if err != nil {
		return fmt.Errorf("backup: open restored database: %w", err)
	}
	publishedSchemaVersion, schemaErr := restoredDatabase.SchemaVersion(ctx)
	closeErr := restoredDatabase.Close()
	if err := errors.Join(schemaErr, closeErr); err != nil {
		return fmt.Errorf("backup: finalize restored database schema: %w", err)
	}
	if err := ownedVault.Close(); err != nil {
		return fmt.Errorf("backup: close restored Vault: %w", err)
	}
	vaultOpen = false
	committedBlobs := cloneArtifacts(manifest.Blobs)
	if err := removeSQLiteSidecarsRoot(staging.directory, databasePath); err != nil {
		return fmt.Errorf("backup: remove restored database sidecars before qualification: %w", err)
	}
	databaseArtifact, err := freezeQualifiedDatabaseArtifact(
		ctx,
		staging.directory,
		func() error {
			if hooks.beforeRestoreQualification != nil {
				if err := hooks.beforeRestoreQualification(databaseDestination); err != nil {
					return fmt.Errorf("restore qualification hook: %w", err)
				}
			}
			return qualifyRestoredVaultRoot(ctx, staging.directory, publishedSchemaVersion, committedBlobs)
		},
		hooks.afterRestoreQualificationBeforeCommitment,
	)
	if err != nil {
		return fmt.Errorf("backup: qualify and freeze restored database commitment: %w", err)
	}
	commitment := restoredVaultCommitment{
		schemaVersion: publishedSchemaVersion,
		database:      databaseArtifact,
		blobs:         committedBlobs,
	}
	if err := verifyRestoredVaultRoot(ctx, staging.directory, commitment); err != nil {
		return fmt.Errorf("backup: verify staged restored Vault: %w", err)
	}
	if err := syncRestoredTreeDirectoriesRoot(ctx, staging.directory, commitment.blobs); err != nil {
		return fmt.Errorf("backup: sync restored Vault directories: %w", err)
	}
	if err := target.parent.verifyPath(); err != nil {
		return fmt.Errorf("backup: restore destination parent changed before publication: %w", err)
	}
	publication, publishErr := publishPreparedDirectory(
		ctx,
		staging,
		target,
		func(ctx context.Context, published *retainedDirectory) error {
			return verifyRestoredVaultRoot(ctx, published, commitment)
		},
		hooks,
	)
	publicationConsumed = publication.stagingConsumed
	if publishErr != nil {
		return fmt.Errorf("backup: publish restored Vault: %w", publishErr)
	}
	return nil
}

func removeSQLiteSidecarsRoot(root *retainedDirectory, relative string) error {
	var failures []error
	for _, sidecar := range []string{relative + "-wal", relative + "-shm"} {
		if err := root.root.Remove(filepath.FromSlash(sidecar)); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove %s: %w", filepath.Base(sidecar), err))
		}
	}
	return errors.Join(failures...)
}
