package backup

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
)

func (c *Coordinator) cleanupLiveVerifyScratch(
	ctx context.Context,
	source *retainedDirectory,
	scratchParent string,
) (ScratchCleanupSummary, error) {
	if source == nil || source.root == nil || source.identity.info == nil {
		return ScratchCleanupSummary{}, failVerify(FailureInvalid, errors.New("backup: verification source is unavailable"))
	}
	return cleanupVerifyScratch(
		ctx,
		scratchParent,
		maxResiduePageSize,
		func(scratch *retainedDirectory) error {
			return errors.Join(
				validateOwnerOnlyVerifyScratch(scratch),
				rejectRetainedDirectoryOverlap(c.activeVault, scratch, ErrActiveVaultOverlap),
				rejectRetainedDirectoryOverlap(
					source, scratch, errors.New("backup: verification scratch directory overlaps source"),
				),
			)
		},
		c.rejectActiveVaultOverlap,
	)
}

// CleanupVerifyScratch performs one explicit bounded startup-cleanup pass in
// the dedicated ScratchParent used by Verify. It accepts only verify-kind
// authoritative receipts and uses their immutable filesystem identity binding;
// conflicts are retained for operator attention. Truncated is never hidden.
func (c *Coordinator) CleanupVerifyScratch(
	ctx context.Context,
	scratchParent string,
	limit int,
) (ScratchCleanupSummary, error) {
	if c == nil {
		return ScratchCleanupSummary{}, &classifiedFailure{
			class: FailureInvalid,
			cause: errors.New("backup: coordinator is not initialized"),
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return ScratchCleanupSummary{}, &classifiedFailure{
			class: FailureInvalid,
			cause: errors.New("backup: coordinator is not initialized"),
		}
	}
	result, err := cleanupVerifyScratch(
		ctx,
		scratchParent,
		limit,
		func(scratch *retainedDirectory) error {
			return rejectRetainedDirectoryOverlap(c.activeVault, scratch, ErrActiveVaultOverlap)
		},
		c.rejectActiveVaultOverlap,
	)
	if err == nil {
		return result, nil
	}
	class := classifyBackupFailure(err)
	return result, &classifiedFailure{class: class, cause: err}
}

func cleanupVerifyScratch(
	ctx context.Context,
	scratchParent string,
	limit int,
	scratchGuard func(*retainedDirectory) error,
	residueGuard residueRecoveryGuard,
) (result ScratchCleanupSummary, resultErr error) {
	if ctx == nil || strings.TrimSpace(scratchParent) == "" || limit < 1 || limit > maxResiduePageSize {
		return result, failVerify(FailureInvalid, errors.New("backup: invalid verification scratch cleanup input"))
	}
	if err := ensureResidueRecoverySupported(); err != nil {
		return result, err
	}
	capability, err := openRetainedDirectory(scratchParent)
	if err != nil {
		return result, failVerify(FailureInvalid, err)
	}
	defer func() { resultErr = errors.Join(resultErr, capability.Close()) }()
	return cleanupVerifyScratchRoot(ctx, capability, limit, scratchGuard, residueGuard)
}

func cleanupVerifyScratchRoot(
	ctx context.Context,
	capability *retainedDirectory,
	limit int,
	scratchGuard func(*retainedDirectory) error,
	residueGuard residueRecoveryGuard,
) (result ScratchCleanupSummary, resultErr error) {
	if ctx == nil || capability == nil || capability.root == nil ||
		limit < 1 || limit > maxResiduePageSize {
		return result, failVerify(FailureInvalid, errors.New("backup: invalid retained verification scratch cleanup input"))
	}
	if err := ensureResidueRecoverySupported(); err != nil {
		return result, err
	}
	if err := validateVerifyScratchParent(capability); err != nil {
		return result, err
	}
	if scratchGuard == nil || residueGuard == nil {
		return result, failVerify(FailureInvalid, errors.New("backup: verification scratch guards are unavailable"))
	}
	if err := scratchGuard(capability); err != nil {
		return result, failVerify(FailureInvalid, err)
	}
	page, err := listResiduesRoot(ctx, capability, limit)
	if err != nil {
		return result, err
	}
	result.Truncated = page.Truncated
	for _, item := range page.Items {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(ErrCleanupResidual, err)
		}
		result.Examined++
		if item.Kind != "verify" || item.DestinationName != verifyScratchDestination {
			return result, failVerify(
				FailureInvalid,
				errors.New("backup: verification scratch parent contains another residue target"),
			)
		}
		if item.State == ResidueStateConflict {
			return result, errors.Join(ErrCleanupResidual, ErrResidueConflict)
		}
		if item.State == ResidueStatePublicationUncertain {
			return result, ErrPublicationUncertain
		}
		if item.State != ResidueStateStaging && item.State != ResidueStateReceiptOnly {
			return result, errors.Join(
				ErrCleanupResidual,
				errors.New("backup: unsupported verification residue state"),
			)
		}
		if err := capability.verifyPath(); err != nil {
			return result, errors.Join(ErrCleanupResidual, err)
		}
		if err := recoverResidueRoot(ctx, capability, item, residueGuard, nil); err != nil {
			return result, errors.Join(ErrCleanupResidual, err)
		}
		if err := capability.verifyPath(); err != nil {
			return result, errors.Join(ErrCleanupResidual, err)
		}
		result.Removed++
	}
	if err := capability.verifyPath(); err != nil {
		return result, errors.Join(ErrCleanupResidual, err)
	}
	return result, nil
}

func cleanupVerifyStaging(staging *stagingDirectory, parent *retainedDirectory) error {
	if parent == nil {
		return errors.Join(ErrCleanupResidual, errors.New("backup: verification scratch parent is unavailable"))
	}
	if err := parent.verifyPath(); err != nil {
		return errors.Join(
			ErrCleanupResidual,
			err,
			closeStagingCreationWitness(staging),
			closeResidueLease(staging),
			staging.directory.Close(),
		)
	}
	cleanupErr := cleanupStagingTree(staging, parent, "verification scratch")
	afterErr := parent.verifyPath()
	return errors.Join(
		cleanupErr,
		afterErr,
		closeStagingCreationWitness(staging),
		closeResidueLease(staging),
		staging.directory.Close(),
	)
}

func rejectVerifyScratchOverlap(source, scratchParent *retainedDirectory) error {
	if source == nil || source.root == nil || source.identity.info == nil ||
		scratchParent == nil || scratchParent.root == nil || scratchParent.identity.info == nil {
		return errors.New("backup: invalid verification source or scratch capability")
	}
	return visitRetainedAncestorsFromWitness(scratchParent, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, source.identity.info) {
			return errors.New("backup: verification scratch directory overlaps source")
		}
		return nil
	})
}

func rejectRetainedDirectoryOverlap(left, right *retainedDirectory, sentinel error) error {
	if left == nil || left.root == nil || left.identity.info == nil ||
		right == nil || right.root == nil || right.identity.info == nil || sentinel == nil {
		return errors.New("backup: invalid retained overlap capabilities")
	}
	if err := visitRetainedAncestorsFromWitness(right, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, left.identity.info) {
			return sentinel
		}
		return nil
	}); err != nil {
		return err
	}
	return visitRetainedAncestorsFromWitness(left, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, right.identity.info) {
			return sentinel
		}
		return nil
	})
}

func validateVerifyScratchParent(directory *retainedDirectory) (resultErr error) {
	if directory == nil || directory.root == nil || directory.identity.info == nil {
		return failVerify(FailureInvalid, errors.New("backup: verification scratch capability is unavailable"))
	}
	probe, err := directory.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, probe.Close()) }()
	info, err := probe.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, directory.identity.info) {
		if err == nil {
			err = errors.New("backup: verification scratch identity differs from retained root")
		}
		return failVerify(FailureInvalid, err)
	}
	if err := vault.ValidateLocalDirectory(probe); err != nil {
		if errors.Is(err, vault.ErrRemoteUnsupported) || errors.Is(err, vault.ErrCloudSyncUnsupported) ||
			errors.Is(err, vault.ErrUnsafeMedia) {
			return failVerify(FailureUnsupported, err)
		}
		return failVerify(FailureInvalid, err)
	}
	if err := directory.verifyPath(); err != nil {
		return failVerify(FailureInvalid, err)
	}
	return nil
}
