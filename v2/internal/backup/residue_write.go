package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

type residueReceiptWriteFunc func(*os.File, []byte) (int, error)

type persistedResidueFile struct {
	file      *os.File
	info      os.FileInfo
	published bool
}

func createResidueReceiptWithHooks(
	parent *retainedDirectory,
	staging *stagingDirectory,
	write residueReceiptWriteFunc,
	afterTempCreate func(*os.File) error,
) error {
	if parent == nil || parent.root == nil || staging == nil {
		return errors.New("backup: invalid residue receipt creation")
	}
	parentIdentity, err := persistentDirectoryIdentityToken(parent)
	if err != nil {
		return fmt.Errorf("backup: retain residue parent identity: %w", err)
	}
	staging.parentIdentity = parentIdentity
	receipt := receiptForStaging(staging)
	receipt.Revision, err = residueReceiptRevision(receipt)
	if err != nil {
		return err
	}
	staging.revision = receipt.Revision
	if err := validateResidueReceipt(receipt); err != nil {
		return err
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if len(encoded) > maxResidueReceiptBytes {
		return errors.New("backup: residue receipt exceeds size limit")
	}
	name := residueReceiptName(staging.operationID)
	persisted, persistErr := persistCanonicalResidueFile(
		parent,
		residueTempName(staging.operationID, "receipt"),
		name,
		encoded,
		true,
		write,
		afterTempCreate,
	)
	if persisted.published {
		staging.receiptName = name
		staging.receiptIdentity = persisted.info
		staging.receiptLease = persisted.file
	}
	if persistErr != nil {
		primary := fmt.Errorf("backup: persist residue receipt atomically: %w", persistErr)
		if persisted.published {
			return errors.Join(primary, removeResidueReceipt(parent, staging))
		}
		return primary
	}
	return nil
}

func residueTempName(id, kind string) string {
	return residueTempPrefix + id + "-" + kind + ".tmp"
}

func persistCanonicalResidueFile(
	parent *retainedDirectory,
	tempName, finalName string,
	encoded []byte,
	lease bool,
	write residueReceiptWriteFunc,
	afterTempCreate func(*os.File) error,
) (persisted persistedResidueFile, resultErr error) {
	if parent == nil || parent.root == nil || parent.syncHandle == nil ||
		!validResidueLeaf(tempName) || !validResidueLeaf(finalName) || len(encoded) == 0 {
		return persistedResidueFile{}, errors.New("backup: invalid canonical residue file")
	}
	file, err := parent.root.OpenFile(tempName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return persistedResidueFile{}, err
	}
	locked := false
	cleanupTemp := func(cause error) (persistedResidueFile, error) {
		info, statErr := file.Stat()
		var unlockErr error
		if locked {
			unlockErr = unlockResidueFile(file)
			locked = false
		}
		closeErr := file.Close()
		var removeErr error
		if info != nil {
			removeErr = removeOwnedReceiptFile(parent, tempName, info)
		}
		var syncErr error
		if removeErr == nil {
			syncErr = syncRetainedDirectory(parent)
		}
		cleanupErr := errors.Join(statErr, unlockErr, closeErr, removeErr, syncErr)
		if cleanupErr != nil {
			cleanupErr = errors.Join(ErrCleanupResidual, cleanupErr)
		}
		return persistedResidueFile{}, errors.Join(cause, cleanupErr)
	}
	if lease {
		if err := lockResidueFile(file, true); err != nil {
			return cleanupTemp(fmt.Errorf("lock residue temp file: %w", err))
		}
		locked = true
	}
	if afterTempCreate != nil {
		if err := afterTempCreate(file); err != nil {
			return cleanupTemp(err)
		}
	}
	if err := file.Truncate(0); err != nil {
		return cleanupTemp(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return cleanupTemp(err)
	}
	if write == nil {
		write = func(file *os.File, data []byte) (int, error) { return file.Write(data) }
	}
	if err := writeFullResidueReceipt(file, encoded, write); err != nil {
		return cleanupTemp(err)
	}
	if err := file.Sync(); err != nil {
		return cleanupTemp(err)
	}
	info, err := file.Stat()
	if err != nil {
		return cleanupTemp(err)
	}
	current, err := parent.root.Lstat(tempName)
	if err != nil || !info.Mode().IsRegular() || current.Mode()&os.ModeSymlink != 0 ||
		!current.Mode().IsRegular() || !os.SameFile(info, current) {
		if err == nil {
			err = errors.New("backup: residue temp identity changed before publication")
		}
		return cleanupTemp(err)
	}
	consumed, err := publishResidueFile(parent, tempName, finalName)
	if err != nil || !consumed {
		if err == nil {
			err = errors.New("backup: residue publication did not consume temp file")
		}
		return cleanupTemp(err)
	}
	persisted = persistedResidueFile{file: file, info: info, published: true}
	finalInfo, finalErr := parent.root.Lstat(finalName)
	_, tempErr := parent.root.Lstat(tempName)
	if tempErr == nil {
		tempErr = errors.New("backup: residue temp name remains after publication")
	} else if errors.Is(tempErr, os.ErrNotExist) {
		tempErr = nil
	}
	if finalErr == nil && (finalInfo.Mode()&os.ModeSymlink != 0 || !finalInfo.Mode().IsRegular() ||
		!os.SameFile(info, finalInfo)) {
		finalErr = errors.New("backup: residue final identity differs from published temp")
	}
	if err := errors.Join(finalErr, tempErr); err != nil {
		return persisted, err
	}
	if err := syncRetainedDirectory(parent); err != nil {
		return persisted, fmt.Errorf("sync residue publication parent: %w", err)
	}
	return persisted, nil
}

func writeFullResidueReceipt(file *os.File, encoded []byte, write residueReceiptWriteFunc) error {
	for offset := 0; offset < len(encoded); {
		written, err := write(file, encoded[offset:])
		if written < 0 || written > len(encoded)-offset {
			return errors.New("backup: invalid residue receipt write count")
		}
		offset += written
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func bindingForStaging(staging *stagingDirectory) residueBinding {
	return residueBinding{
		Version:         residueBindingVersion,
		ID:              staging.operationID,
		ReceiptRevision: staging.revision,
		ParentIdentity:  staging.parentIdentity,
		Kind:            staging.kind,
		StagingName:     staging.name,
		DestinationName: staging.destinationName,
		TreeIdentity:    staging.identityToken,
	}
}

func validateResidueBinding(binding residueBinding, receipt residueReceipt) error {
	if binding.Version != residueBindingVersion || binding.ID != receipt.ID ||
		binding.ReceiptRevision != receipt.Revision || binding.ParentIdentity != receipt.ParentIdentity ||
		binding.Kind != receipt.Kind || binding.StagingName != receipt.StagingName ||
		binding.DestinationName != receipt.DestinationName ||
		len(binding.TreeIdentity) == 0 || len(binding.TreeIdentity) > 256 {
		return errors.New("backup: residue identity binding differs from its receipt")
	}
	return nil
}

func createResidueBinding(parent *retainedDirectory, staging *stagingDirectory) error {
	if parent == nil || parent.root == nil || staging == nil || staging.identityToken == "" {
		return errors.New("backup: invalid residue identity binding creation")
	}
	receipt := receiptForStaging(staging)
	binding := bindingForStaging(staging)
	if err := validateResidueBinding(binding, receipt); err != nil {
		return err
	}
	encoded, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if len(encoded) > maxResidueBindingBytes {
		return errors.New("backup: residue identity binding exceeds size limit")
	}
	name := residueBindingName(staging.operationID)
	persisted, persistErr := persistCanonicalResidueFile(
		parent,
		residueTempName(staging.operationID, "identity"),
		name,
		encoded,
		false,
		nil,
		nil,
	)
	if persisted.published {
		staging.bindingName = name
		staging.bindingIdentity = persisted.info
	}
	var closeErr error
	if persisted.file != nil {
		closeErr = persisted.file.Close()
	}
	return errors.Join(persistErr, closeErr)
}

func closeResidueLease(staging *stagingDirectory) error {
	if staging == nil || staging.receiptLease == nil {
		return nil
	}
	file := staging.receiptLease
	staging.receiptLease = nil
	return errors.Join(unlockResidueFile(file), file.Close())
}

func removeResidueReceipt(parent *retainedDirectory, staging *stagingDirectory) (resultErr error) {
	if staging == nil || staging.receiptName == "" {
		return nil
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(ErrCleanupResidual, resultErr)
		}
	}()
	if parent == nil || parent.root == nil || staging.receiptIdentity == nil {
		return errors.New("backup: residue receipt identity is unavailable")
	}
	if err := parent.acquireSyncHandle(); err != nil {
		return fmt.Errorf("backup: acquire residue parent sync capability: %w", err)
	}
	info := staging.receiptIdentity
	// Creation keeps a cooperative lease open, while recovery keeps an
	// identity-bound lease. Close either and reacquire the final mutation
	// capability with write sharing denied. The exact canonical receipt and
	// binding are then re-read under those capabilities immediately before the
	// identity-bound deletes.
	if err := closeResidueLease(staging); err != nil {
		return err
	}
	receiptLease, err := openAndLockResidueReceipt(parent, staging.receiptName, info)
	if err != nil {
		return err
	}
	receiptLeaseOpen := true
	defer func() {
		if receiptLeaseOpen {
			resultErr = errors.Join(resultErr, unlockResidueFile(receiptLease), receiptLease.Close())
		}
	}()
	receipt, lockedInfo, err := readLockedResidueReceipt(context.Background(), receiptLease, staging.receiptName)
	if err != nil || receipt != receiptForStaging(staging) || !os.SameFile(info, lockedInfo) {
		return errors.Join(ErrResidueConflict, err)
	}

	var bindingLease *os.File
	bindingLeaseOpen := false
	if staging.bindingName != "" {
		if staging.bindingIdentity == nil {
			return errors.New("backup: residue identity binding identity is unavailable")
		}
		bindingLease, err = openAndLockResidueFile(parent, staging.bindingName, staging.bindingIdentity)
		if err != nil {
			return err
		}
		bindingLeaseOpen = true
		defer func() {
			if bindingLeaseOpen {
				resultErr = errors.Join(resultErr, unlockResidueFile(bindingLease), bindingLease.Close())
			}
		}()
		binding, bindingInfo, readErr := readLockedResidueBinding(
			context.Background(), bindingLease, receipt,
		)
		if readErr != nil || binding != bindingForStaging(staging) ||
			!os.SameFile(bindingInfo, staging.bindingIdentity) {
			return errors.Join(ErrResidueConflict, readErr)
		}
	}
	receiptLeaseOpen = false
	if err := deleteResidueMutationFile(parent, staging.receiptName, info, receiptLease); err != nil {
		return err
	}
	staging.receiptName = ""
	staging.receiptIdentity = nil
	if err := syncRetainedDirectory(parent); err != nil {
		return fmt.Errorf("backup: sync residue receipt removal: %w", err)
	}
	if bindingLease != nil {
		bindingLeaseOpen = false
		if err := deleteResidueMutationFile(
			parent, staging.bindingName, staging.bindingIdentity, bindingLease,
		); err != nil {
			return err
		}
		staging.bindingName = ""
		staging.bindingIdentity = nil
		if err := syncRetainedDirectory(parent); err != nil {
			return fmt.Errorf("backup: sync residue identity binding removal: %w", err)
		}
	}
	return nil
}
