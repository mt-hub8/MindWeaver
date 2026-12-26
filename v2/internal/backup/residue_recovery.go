package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RecoverResidue requires a value returned by ListResidues. It acquires the
// receipt lease non-blockingly, rechecks revision, parent and tree identity,
// then removes only the matching staging tree or receipt. The Coordinator's
// retained active-Vault identity rejects recovery of any tree that is equal
// to, contains, or is contained by the active Vault. A publication-uncertain
// destination and its evidence are never deleted or acknowledged here.
func (c *Coordinator) RecoverResidue(ctx context.Context, parentPath string, expected Residue) (resultErr error) {
	if c == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return errors.New("backup: coordinator is not initialized")
	}
	return recoverResidue(ctx, parentPath, expected, c.rejectActiveVaultOverlap, nil)
}

// ConfirmPublishedBackup resolves an uncertain publication receipt or its
// cleanup-pending binding-only redo state. It first performs the complete
// semantic Verify against an identity-bound scratch parent, then CAS-reopens
// the exact remaining evidence and destination, rechecks the complete immutable
// tree, and removes only that evidence. It never deletes or rewrites the
// published destination.
func (c *Coordinator) ConfirmPublishedBackup(
	ctx context.Context,
	parentPath string,
	expected Residue,
	options VerifyOptions,
) (Outcome, error) {
	return c.confirmPublishedBackup(ctx, parentPath, expected, options, nil)
}

func (c *Coordinator) confirmPublishedBackup(
	ctx context.Context,
	parentPath string,
	expected Residue,
	options VerifyOptions,
	afterFullVerify func() error,
) (Outcome, error) {
	if c == nil || ctx == nil || expected.Kind != "backup" ||
		(expected.State != ResidueStatePublicationUncertain && expected.State != ResidueStatePublicationCleanup) {
		return failedOutcome(FailureInvalid, errors.New("backup: invalid published-backup confirmation input"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return failedOutcome(FailureInvalid, errors.New("backup: coordinator is not initialized"))
	}
	var summary Summary
	err := recoverResidue(
		ctx,
		parentPath,
		expected,
		c.rejectActiveVaultOverlap,
		func(ctx context.Context, published *retainedDirectory) error {
			cleanup, err := c.cleanupLiveVerifyScratch(ctx, published, options.ScratchParent)
			if err == nil && cleanup.Truncated {
				err = errors.Join(ErrCleanupResidual, errors.New("backup: live verification scratch cleanup is truncated"))
			}
			if err != nil {
				return err
			}
			manifest, wire, err := readManifestWireRoot(ctx, published, manifestFileName)
			if err != nil {
				return err
			}
			commitment := sha256.Sum256(wire)
			verified, err := verifyBackup(
				ctx,
				published.path,
				options,
				verifyHooks{},
				func(scratch *retainedDirectory) error {
					return errors.Join(
						validateOwnerOnlyVerifyScratch(scratch),
						rejectRetainedDirectoryOverlap(c.activeVault, scratch, ErrActiveVaultOverlap),
					)
				},
			)
			if err != nil {
				return err
			}
			if afterFullVerify != nil {
				if err := afterFullVerify(); err != nil {
					return err
				}
			}
			if err := published.verifyPath(); err != nil {
				return err
			}
			_, currentWire, err := readManifestWireRoot(ctx, published, manifestFileName)
			if err != nil || sha256.Sum256(currentWire) != commitment {
				return errors.Join(errors.New("backup: published manifest changed during confirmation"), err)
			}
			if err := verifyBackupPublicationRoot(ctx, published, manifest); err != nil {
				return err
			}
			summary = verified
			return nil
		},
	)
	if err == nil {
		return Outcome{Succeeded: true, Summary: summary}, nil
	}
	class := classifyBackupFailure(err)
	outcome := Outcome{Failure: class, CleanupRequired: errors.Is(err, ErrCleanupResidual), Summary: summary}
	return outcome, &classifiedFailure{class: class, cause: err}
}

type residueRecoveryGuard func(*destinationTarget) error
type publishedBackupConfirmation func(context.Context, *retainedDirectory) error

func recoverResidue(
	ctx context.Context,
	parentPath string,
	expected Residue,
	guard residueRecoveryGuard,
	confirmPublishedBackup publishedBackupConfirmation,
) (resultErr error) {
	if ctx == nil {
		return errors.New("backup: nil residue recovery context")
	}
	if err := ensureResidueRecoverySupported(); err != nil {
		return err
	}
	if !validHexToken(expected.ID, 16) || !validHexToken(expected.Revision, sha256.Size) ||
		expected.Identity == "" || !validResidueLeaf(expected.StagingName) ||
		!validDestinationLeaf(expected.DestinationName) {
		return errors.New("backup: invalid expected residue")
	}
	parent, err := openRetainedDirectory(parentPath)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, parent.Close()) }()
	return recoverResidueRoot(ctx, parent, expected, guard, confirmPublishedBackup)
}

func recoverResidueRoot(
	ctx context.Context,
	parent *retainedDirectory,
	expected Residue,
	guard residueRecoveryGuard,
	confirmPublishedBackup publishedBackupConfirmation,
) (resultErr error) {
	if ctx == nil || parent == nil || parent.root == nil {
		return errors.New("backup: invalid retained residue recovery")
	}
	if err := ensureResidueRecoverySupported(); err != nil {
		return err
	}
	if !validHexToken(expected.ID, 16) || !validHexToken(expected.Revision, sha256.Size) ||
		expected.Identity == "" || !validResidueLeaf(expected.StagingName) ||
		!validDestinationLeaf(expected.DestinationName) {
		return errors.New("backup: invalid expected residue")
	}
	name := residueReceiptName(expected.ID)
	receipt, receiptInfo, err := readResidueReceipt(ctx, parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return recoverStandaloneResidueBindingRoot(ctx, parent, expected, guard, confirmPublishedBackup)
	}
	if err != nil {
		return err
	}
	lease, err := openAndLockResidueReceipt(parent, name, receiptInfo)
	if err != nil {
		return err
	}
	staging := &stagingDirectory{receiptLease: lease}
	defer func() { resultErr = errors.Join(resultErr, closeResidueLease(staging)) }()
	receipt, lockedInfo, err := readLockedResidueReceipt(ctx, lease, name)
	if err != nil || !os.SameFile(receiptInfo, lockedInfo) {
		return errors.Join(ErrResidueConflict, err)
	}
	parentIdentity, err := persistentDirectoryIdentityToken(parent)
	if err != nil {
		return err
	}
	if receipt.ParentIdentity != parentIdentity {
		return ErrResidueConflict
	}
	observation, err := classifyResidue(ctx, parent, receipt)
	if err != nil {
		return err
	}
	actual := residueFromReceipt(receipt, observation)
	if actual != expected {
		return ErrResidueConflict
	}
	staging.name = receipt.StagingName
	staging.operationID = receipt.ID
	staging.revision = receipt.Revision
	staging.kind = receipt.Kind
	staging.destinationName = receipt.DestinationName
	staging.parentIdentity = receipt.ParentIdentity
	staging.identityToken = observation.identity
	staging.receiptName = name
	staging.receiptIdentity = lockedInfo
	if observation.bindingInfo != nil {
		staging.bindingName = residueBindingName(receipt.ID)
		staging.bindingIdentity = observation.bindingInfo
	}
	guardName := receipt.StagingName
	if observation.state == ResidueStatePublicationUncertain {
		guardName = receipt.DestinationName
	}
	if guard != nil {
		if err := guard(&destinationTarget{
			finalPath: filepath.Join(parent.path, guardName),
			finalName: guardName,
			parent:    parent,
		}); err != nil {
			return fmt.Errorf("backup: residue overlaps protected root: %w", err)
		}
	}
	switch observation.state {
	case ResidueStateStaging:
		directory, err := openExpectedDirectory(parent, receipt.StagingName, directoryIdentity{info: observation.stagingInfo})
		if err != nil {
			return errors.Join(ErrCleanupResidual, ErrCleanupIdentityLost, err)
		}
		staging.directory = directory
		return cleanupStagingTree(staging, parent, receipt.Kind)
	case ResidueStatePublicationUncertain:
		if confirmPublishedBackup == nil || receipt.Kind != "backup" {
			return ErrPublicationUncertain
		}
		published, err := openExpectedDirectory(
			parent, receipt.DestinationName, directoryIdentity{info: observation.destinationInfo},
		)
		if err != nil {
			return errors.Join(ErrPublicationUncertain, err)
		}
		verifyErr := confirmPublishedBackup(ctx, published)
		closeErr := published.Close()
		if err := errors.Join(verifyErr, closeErr); err != nil {
			return errors.Join(ErrPublicationUncertain, err)
		}
		return removeResidueReceipt(parent, staging)
	case ResidueStateReceiptOnly:
		return removeResidueReceipt(parent, staging)
	case ResidueStateConflict:
		return ErrResidueConflict
	default:
		return errors.New("backup: unknown residue state")
	}
}

func recoverStandaloneResidueBindingRoot(
	ctx context.Context,
	parent *retainedDirectory,
	expected Residue,
	guard residueRecoveryGuard,
	confirmPublishedBackup publishedBackupConfirmation,
) (resultErr error) {
	// The binding is the durable redo marker for the receipt-removal gap. Hold
	// the parent's sync capability before any verification or mutation so a
	// successful binding deletion can be made durable before returning.
	if err := parent.acquireSyncHandle(); err != nil {
		return fmt.Errorf("backup: acquire cleanup-pending parent sync capability: %w", err)
	}
	name := residueBindingName(expected.ID)
	binding, receipt, info, err := readStandaloneResidueBinding(ctx, parent, name)
	if err != nil {
		return err
	}
	parentIdentity, err := persistentDirectoryIdentityToken(parent)
	if err != nil || binding.ParentIdentity != parentIdentity {
		return errors.Join(ErrResidueConflict, err)
	}
	observation, err := classifyStandaloneResidueBinding(parent, binding, info)
	if err != nil {
		return err
	}
	if residueFromReceipt(receipt, observation) != expected {
		return ErrResidueConflict
	}
	lease, err := openAndLockResidueFile(parent, name, info)
	if err != nil {
		return err
	}
	leaseOpen := true
	defer func() {
		if leaseOpen {
			resultErr = errors.Join(resultErr, unlockResidueFile(lease), lease.Close())
		}
	}()
	lockedBinding, lockedInfo, err := readLockedResidueBinding(ctx, lease, receipt)
	if err != nil || lockedBinding != binding || !os.SameFile(lockedInfo, info) {
		return errors.Join(ErrResidueConflict, err)
	}
	if _, err := parent.root.Lstat(residueReceiptName(expected.ID)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrResidueConflict, err)
	}
	guardName := binding.StagingName
	if observation.state == ResidueStatePublicationCleanup {
		guardName = binding.DestinationName
	}
	if guard != nil {
		if err := guard(&destinationTarget{
			finalPath: filepath.Join(parent.path, guardName), finalName: guardName, parent: parent,
		}); err != nil {
			return fmt.Errorf("backup: cleanup-pending residue overlaps protected root: %w", err)
		}
	}
	switch observation.state {
	case ResidueStateReceiptOnly:
		// The owned tree is already absent. The binding is the sole redo marker.
	case ResidueStatePublicationCleanup:
		if confirmPublishedBackup == nil || binding.Kind != "backup" {
			return ErrPublicationUncertain
		}
		published, err := openExpectedDirectory(
			parent, binding.DestinationName, directoryIdentity{info: observation.destinationInfo},
		)
		if err != nil {
			return errors.Join(ErrPublicationUncertain, err)
		}
		verifyErr := confirmPublishedBackup(ctx, published)
		closeErr := published.Close()
		if err := errors.Join(verifyErr, closeErr); err != nil {
			return errors.Join(ErrPublicationUncertain, err)
		}
	default:
		return ErrResidueConflict
	}
	// Reclassify both admissible states immediately before deleting the sole
	// redo marker. This prevents a tree created after the first observation
	// from being orphaned by a receipt-only cleanup, and also revalidates the
	// published destination identity after the full verification pass.
	current, classifyErr := classifyStandaloneResidueBinding(parent, binding, info)
	if classifyErr != nil || current.state != observation.state ||
		current.identity != observation.identity {
		return errors.Join(ErrResidueConflict, classifyErr)
	}
	lockedBinding, lockedInfo, err = readLockedResidueBinding(ctx, lease, receipt)
	if err != nil || lockedBinding != binding || !os.SameFile(lockedInfo, info) {
		return errors.Join(ErrResidueConflict, err)
	}
	if _, err := parent.root.Lstat(residueReceiptName(expected.ID)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrResidueConflict, err)
	}
	leaseOpen = false
	if err := deleteResidueMutationFile(parent, name, info, lease); err != nil {
		return errors.Join(ErrCleanupResidual, err)
	}
	if err := syncRetainedDirectory(parent); err != nil {
		return errors.Join(ErrCleanupResidual, err)
	}
	return nil
}
