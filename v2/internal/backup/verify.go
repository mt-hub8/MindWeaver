package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	verifyScratchPrefix      = ".mindweaver-verify-"
	verifyScratchDestination = "verify-scratch"
)

// VerifyOptions controls the one temporary copy needed for SQLite semantic
// qualification. ScratchParent must be an existing, application-owned,
// fixed-local directory dedicated to verification scratch that the caller has
// already capability-validated. Verify independently revalidates that exact
// retained handle as fixed-local before writing. It must not equal the backup
// source or be inside it. Progress is synchronous: Verify contains a panic,
// but deliberately does not spawn or time out the callback, so blocking it
// blocks Verify and violates this contract.
type VerifyOptions struct {
	ScratchParent string
	Progress      func(Progress)
}

type verifyHooks struct {
	afterScratchSecured        func(*stagingDirectory) error
	afterDatabaseCopy          func(*stagingDirectory) error
	afterDatabaseQualification func(*retainedDirectory, *stagingDirectory) error
	beforeBlobHash             func(int) error
	beforeScratchCleanup       func(*stagingDirectory) error
}

// Verify proves that source is an exact, self-consistent backup while keeping
// source read-only for the entire call. Only the database is copied, with a
// strict manifest size bound, into an identity-bound private scratch tree. The
// Coordinator retains the active Vault identity and rejects scratch equal to,
// inside, or containing that Vault.
func (c *Coordinator) Verify(ctx context.Context, source string, options VerifyOptions) (Outcome, error) {
	if c == nil {
		return failedOutcome(FailureInvalid, errors.New("backup: coordinator is not initialized"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return failedOutcome(FailureInvalid, errors.New("backup: coordinator is not initialized"))
	}
	summary, err := verifyBackup(ctx, source, options, verifyHooks{}, func(scratch *retainedDirectory) error {
		return rejectRetainedDirectoryOverlap(c.activeVault, scratch, ErrActiveVaultOverlap)
	})
	return outcomeFromResult(summary, err)
}

// VerifyLiveBackup is the normal-mode verification boundary. In addition to
// binding the active Vault and verification source, it requires the reopened
// scratch parent itself to remain current-user owned with a protected
// owner-only DACL immediately before any database bytes are copied.
func (c *Coordinator) VerifyLiveBackup(ctx context.Context, source string, options VerifyOptions) (Outcome, error) {
	if c == nil {
		return failedOutcome(FailureInvalid, errors.New("backup: coordinator is not initialized"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return failedOutcome(FailureInvalid, errors.New("backup: coordinator is not initialized"))
	}
	sourceRoot, err := openRetainedDirectory(source)
	if err != nil {
		return failedOutcome(FailureInvalid, errors.New("backup: verification source is unavailable"))
	}
	cleanup, cleanupErr := c.cleanupLiveVerifyScratch(ctx, sourceRoot, options.ScratchParent)
	cleanupErr = errors.Join(cleanupErr, sourceRoot.Close())
	if cleanupErr == nil && cleanup.Truncated {
		cleanupErr = errors.Join(ErrCleanupResidual, errors.New("backup: live verification scratch cleanup is truncated"))
	}
	if cleanupErr != nil {
		return outcomeFromResult(Summary{}, cleanupErr)
	}
	summary, err := verifyBackup(ctx, source, options, verifyHooks{}, func(scratch *retainedDirectory) error {
		return errors.Join(
			validateOwnerOnlyVerifyScratch(scratch),
			rejectRetainedDirectoryOverlap(c.activeVault, scratch, ErrActiveVaultOverlap),
		)
	})
	return outcomeFromResult(summary, err)
}

// VerifyStandalone verifies a backup without requiring an active Vault,
// database, or blob store. The source remains read-only. ScratchParent is
// retained and independently proven fixed-local before any temporary write;
// source/scratch overlap is rejected by the shared verification kernel.
func VerifyStandalone(ctx context.Context, source string, options VerifyOptions) (Outcome, error) {
	summary, err := verifyBackup(ctx, source, options, verifyHooks{}, validateOwnerOnlyVerifyScratch)
	return outcomeFromResult(summary, err)
}

func verifyBackup(
	ctx context.Context,
	source string,
	options VerifyOptions,
	hooks verifyHooks,
	scratchGuard func(*retainedDirectory) error,
) (summary Summary, resultErr error) {
	if ctx == nil {
		return summary, failVerify(FailureInvalid, errors.New("backup: nil verification context"))
	}
	if strings.TrimSpace(source) == "" || strings.TrimSpace(options.ScratchParent) == "" {
		return summary, failVerify(FailureInvalid, errors.New("backup: verification paths must not be empty"))
	}
	if err := ensureStagingCleanupSupported(); err != nil {
		return summary, err
	}

	progress := Progress{Phase: PhaseManifest}
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	sourceRoot, err := openRetainedDirectory(source)
	if err != nil {
		return summary, failVerify(FailureInvalid, fmt.Errorf("backup: open verification source: %w", err))
	}
	defer func() {
		resultErr = errors.Join(resultErr, sourceRoot.Close())
	}()
	manifestWitness, manifestInfo, err := openRootRegularFile(sourceRoot, manifestFileName)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	defer func() {
		stableErr := verifyOpenedRootFile(sourceRoot, manifestFileName, manifestWitness, manifestInfo)
		if stableErr != nil {
			stableErr = failVerify(FailureCorrupt, stableErr)
		}
		resultErr = errors.Join(resultErr, stableErr, manifestWitness.Close())
	}()
	manifest, manifestWire, err := readManifestWireRoot(ctx, sourceRoot, manifestFileName)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	if int64(len(manifestWire)) != manifestInfo.Size() {
		return summary, failVerify(FailureCorrupt, errors.New("backup: manifest changed while establishing source commitment"))
	}
	if err := verifyOpenedRootFile(sourceRoot, manifestFileName, manifestWitness, manifestInfo); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	totalBytes, err := manifestAggregateBytes(manifest)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	summary = Summary{
		SchemaVersion:     manifest.SchemaVersion,
		ArtifactCount:     len(manifest.Blobs) + 1,
		BlobCount:         len(manifest.Blobs),
		DatabaseBytes:     manifest.Database.Size,
		ReferencedBlobIDs: len(manifest.Blobs),
	}
	progress.ArtifactCount = summary.ArtifactCount
	progress.BlobCount = summary.BlobCount
	progress.TotalBytes = totalBytes

	progress.Phase = PhaseExactTree
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	if err := verifyExactTreeRoot(ctx, sourceRoot, manifest); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}

	databaseWitness, databaseInfo, err := openRootRegularFile(sourceRoot, manifest.Database.Path)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	defer func() {
		stableErr := verifyOpenedRootFile(sourceRoot, manifest.Database.Path, databaseWitness, databaseInfo)
		if stableErr != nil {
			stableErr = failVerify(FailureCorrupt, stableErr)
		}
		resultErr = errors.Join(resultErr, stableErr, databaseWitness.Close())
	}()
	blobInitialIdentities, err := captureRootArtifactIdentities(ctx, sourceRoot, manifest.Blobs)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}

	progress.Phase = PhaseArtifactHashes
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	beforeDatabase, beforeDatabaseIdentity, err := inspectRootFileIdentity(
		ctx,
		sourceRoot,
		manifest.Database.Path,
		"",
	)
	if err != nil || beforeDatabase != manifest.Database {
		if err == nil {
			err = errors.New("backup: database size or SHA-256 differs from manifest")
		}
		return summary, failVerify(FailureCorrupt, err)
	}
	progress.ArtifactsVerified++
	progress.VerifiedBytes += beforeDatabase.Size
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}

	scratchParent, err := openRetainedDirectory(options.ScratchParent)
	if err != nil {
		return summary, failVerify(FailureInvalid, fmt.Errorf("backup: open verification scratch parent: %w", err))
	}
	defer func() {
		resultErr = errors.Join(resultErr, scratchParent.Close())
	}()
	if err := validateVerifyScratchParent(scratchParent); err != nil {
		return summary, err
	}
	if scratchGuard == nil {
		return summary, failVerify(FailureInvalid, errors.New("backup: verification scratch guard is unavailable"))
	}
	if err := scratchGuard(scratchParent); err != nil {
		return summary, failVerify(FailureInvalid, err)
	}
	if err := rejectVerifyScratchOverlap(sourceRoot, scratchParent); err != nil {
		return summary, failVerify(FailureInvalid, err)
	}
	staging, err := createStagingDirectory(scratchParent, verifyScratchPrefix, verifyScratchDestination)
	if err != nil {
		return summary, err
	}
	cleanupPending := true
	defer func() {
		if cleanupPending {
			resultErr = classifyPrincipalOperationError(resultErr)
			resultErr = errors.Join(resultErr, cleanupVerifyStaging(staging, scratchParent))
		}
	}()
	if err := secureVerifyScratchDirectory(staging.creationWitness); err != nil {
		return summary, err
	}
	if hooks.afterScratchSecured != nil {
		if err := hooks.afterScratchSecured(staging); err != nil {
			return summary, err
		}
	}
	if err := staging.directory.root.MkdirAll("data", 0o700); err != nil {
		return summary, fmt.Errorf("backup: create verification scratch data directory: %w", err)
	}

	progress.Phase = PhaseDatabaseCopy
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	if _, err := databaseWitness.Seek(0, io.SeekStart); err != nil {
		return summary, err
	}
	databaseCopy, err := staging.directory.root.OpenFile(
		filepath.FromSlash(databasePath),
		os.O_RDWR|os.O_CREATE|os.O_EXCL,
		0o600,
	)
	if err != nil {
		return summary, err
	}
	if err := applyVerifyScratchPathSecurity(filepath.Join(staging.directory.path, filepath.FromSlash(databasePath))); err != nil {
		_ = databaseCopy.Close()
		return summary, err
	}
	if err := secureVerifyScratchFile(databaseCopy); err != nil {
		_ = databaseCopy.Close()
		return summary, err
	}
	written, copyErr := copyContext(ctx, databaseCopy, io.LimitReader(databaseWitness, manifest.Database.Size+1))
	syncErr := databaseCopy.Sync()
	closeErr := databaseCopy.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return summary, err
	}
	if written != manifest.Database.Size {
		return summary, failVerify(FailureCorrupt, errors.New("backup: database size changed during scratch copy"))
	}
	if err := verifyOpenedRootFile(sourceRoot, manifest.Database.Path, databaseWitness, databaseInfo); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	if hooks.afterDatabaseCopy != nil {
		if err := hooks.afterDatabaseCopy(staging); err != nil {
			return summary, err
		}
	}

	progress.Phase = PhaseDatabaseQualification
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	qualified, err := freezeQualifiedDatabaseArtifact(
		ctx,
		staging.directory,
		func() error {
			return qualifyRestoredDatabaseRoot(ctx, staging.directory, manifest.SchemaVersion, manifest.Blobs)
		},
		nil,
	)
	if err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	if qualified.Path != manifest.Database.Path || qualified.Size != manifest.Database.Size ||
		qualified.SHA256 != manifest.Database.SHA256 || qualified.BlobID != manifest.Database.BlobID {
		return summary, failVerify(FailureCorrupt, errors.New("backup: qualified database differs from manifest"))
	}
	if err := removeSQLiteSidecarsRoot(staging.directory, databasePath); err != nil {
		return summary, err
	}
	if hooks.afterDatabaseQualification != nil {
		if err := hooks.afterDatabaseQualification(sourceRoot, staging); err != nil {
			return summary, err
		}
	}

	progress.Phase = PhaseSourceRecheck
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	recheckedManifest, recheckedWire, err := readManifestWireRoot(ctx, sourceRoot, manifestFileName)
	if err != nil || !bytes.Equal(recheckedWire, manifestWire) {
		if err == nil {
			err = errors.New("backup: manifest bytes changed across verification")
		}
		return summary, failVerify(FailureCorrupt, err)
	}
	if err := validateManifestEquality(manifest, recheckedManifest); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	if err := verifyOpenedRootFile(sourceRoot, manifestFileName, manifestWitness, manifestInfo); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	if err := verifyExactTreeRoot(ctx, sourceRoot, manifest); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	afterDatabase, afterDatabaseIdentity, err := inspectRootFileIdentity(
		ctx,
		sourceRoot,
		manifest.Database.Path,
		"",
	)
	if err != nil || afterDatabase != beforeDatabase {
		if err == nil {
			err = errors.New("backup: source database changed across verification")
		}
		return summary, failVerify(FailureCorrupt, err)
	}
	if !os.SameFile(databaseInfo, beforeDatabaseIdentity) ||
		!os.SameFile(beforeDatabaseIdentity, afterDatabaseIdentity) ||
		!beforeDatabaseIdentity.ModTime().Equal(afterDatabaseIdentity.ModTime()) {
		return summary, failVerify(FailureCorrupt, errors.New("backup: source database identity changed across verification"))
	}
	if err := verifyOpenedRootFile(sourceRoot, manifest.Database.Path, databaseWitness, databaseInfo); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	blobHashedIdentities := make([]os.FileInfo, len(manifest.Blobs))
	for index, artifact := range manifest.Blobs {
		if hooks.beforeBlobHash != nil {
			if err := hooks.beforeBlobHash(index); err != nil {
				return summary, err
			}
		}
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		actual, identity, err := inspectRootFileIdentity(ctx, sourceRoot, artifact.Path, artifact.BlobID)
		if err != nil || actual != artifact {
			if err == nil {
				err = errors.New("backup: blob size or SHA-256 differs from manifest")
			}
			return summary, failVerify(FailureCorrupt, err)
		}
		if !os.SameFile(blobInitialIdentities[index], identity) ||
			!blobInitialIdentities[index].ModTime().Equal(identity.ModTime()) {
			return summary, failVerify(FailureCorrupt, errors.New("backup: blob identity changed across verification"))
		}
		blobHashedIdentities[index] = identity
		progress.ArtifactsVerified++
		progress.BlobsVerified++
		progress.VerifiedBytes += artifact.Size
		if err := emitVerifyProgress(options.Progress, progress); err != nil {
			return summary, err
		}
	}

	progress.Phase = PhaseCleanup
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	if hooks.beforeScratchCleanup != nil {
		if err := hooks.beforeScratchCleanup(staging); err != nil {
			return summary, err
		}
	}
	cleanupErr := cleanupVerifyStaging(staging, scratchParent)
	cleanupPending = false
	if cleanupErr != nil {
		return summary, cleanupErr
	}
	if err := verifyFinalSourceCommitment(
		ctx,
		sourceRoot,
		manifest,
		manifestWire,
		manifestWitness,
		manifestInfo,
		databaseWitness,
		databaseInfo,
		afterDatabaseIdentity,
		blobInitialIdentities,
		blobHashedIdentities,
	); err != nil {
		return summary, failVerify(FailureCorrupt, err)
	}
	summary.VerifiedBytes = progress.VerifiedBytes
	progress.Phase = PhaseComplete
	if err := emitVerifyProgress(options.Progress, progress); err != nil {
		return summary, err
	}
	return summary, nil
}
