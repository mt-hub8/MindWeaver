package backup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type stagingDirectory struct {
	name            string
	directory       *retainedDirectory
	creationWitness *os.File
	operationID     string
	revision        string
	kind            string
	destinationName string
	parentIdentity  string
	identityToken   string
	receiptName     string
	receiptIdentity os.FileInfo
	receiptLease    *os.File
	bindingName     string
	bindingIdentity os.FileInfo
}

func cleanupStagingTree(staging *stagingDirectory, parent *retainedDirectory, kind string) error {
	if err := cleanupOwnedStaging(staging, parent, kind); err != nil {
		return err
	}
	if err := removeResidueReceipt(parent, staging); err != nil {
		return errors.Join(ErrCleanupResidual, err)
	}
	return nil
}

type stagingCreationHooks struct {
	afterReceiptTempCreate func(*os.File) error
	afterReceiptDurable    func(*stagingDirectory) error
	afterAtomicCreate      func(*stagingDirectory) error
	afterRootAdopted       func(*stagingDirectory) error
	afterChildSync         func(*stagingDirectory) error
	afterDirectoryDurable  func(*stagingDirectory) error
	afterBindingDurable    func(*stagingDirectory) error
	persistBinding         func(*retainedDirectory, *stagingDirectory) error
}

func createStagingDirectory(parent *retainedDirectory, prefix, destinationName string) (*stagingDirectory, error) {
	return createStagingDirectoryWithHooks(parent, prefix, destinationName, stagingCreationHooks{})
}

func createStagingDirectoryWithHooks(
	parent *retainedDirectory,
	prefix, destinationName string,
	hooks stagingCreationHooks,
) (*stagingDirectory, error) {
	if parent == nil || parent.root == nil || prefix == "" || !validResidueLeaf(destinationName) {
		return nil, errors.New("backup: invalid staging parent")
	}
	kind, err := residueKindForPrefix(prefix)
	if err != nil {
		return nil, err
	}
	if err := parent.acquireSyncHandle(); err != nil {
		return nil, fmt.Errorf("backup: acquire staging parent sync capability: %w", err)
	}
	for range 100 {
		var entropy [16]byte
		if _, err := rand.Read(entropy[:]); err != nil {
			return nil, err
		}
		operationID := hex.EncodeToString(entropy[:])
		name := prefix + operationID
		if name == destinationName {
			continue
		}
		staging := &stagingDirectory{
			name:            name,
			operationID:     operationID,
			kind:            kind,
			destinationName: destinationName,
		}
		if err := createResidueReceiptWithHooks(parent, staging, nil, hooks.afterReceiptTempCreate); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, errors.Join(err, closeResidueLease(staging))
		}
		if hooks.afterReceiptDurable != nil {
			if err := hooks.afterReceiptDurable(staging); err != nil {
				return nil, errors.Join(err, removeResidueReceipt(parent, staging), closeResidueLease(staging))
			}
		}
		creationWitness, created, err := createRetainedStagingLeaf(parent, name, kind == "verify")
		if err != nil {
			if errors.Is(err, ErrCleanupResidual) {
				return nil, errors.Join(err, closeResidueLease(staging))
			}
			removeErr := removeResidueReceipt(parent, staging)
			if errors.Is(err, os.ErrExist) && removeErr == nil {
				continue
			}
			return nil, errors.Join(err, removeErr, closeResidueLease(staging))
		}
		staging.creationWitness = creationWitness
		if hooks.afterAtomicCreate != nil {
			if err := hooks.afterAtomicCreate(staging); err != nil {
				return nil, retainFailedStaging(staging, err)
			}
		}
		entry, err := parent.root.Lstat(name)
		if err != nil || entry.Mode()&os.ModeSymlink != 0 || !entry.IsDir() || !os.SameFile(created, entry) {
			if err == nil {
				err = errors.New("backup: created staging leaf differs from its retained creation handle")
			}
			return nil, retainFailedStaging(staging, err)
		}
		identity := directoryIdentity{info: created}
		root, err := parent.root.OpenRoot(name)
		if err != nil {
			return nil, retainFailedStaging(staging, err)
		}
		entryAfter, entryErr := parent.root.Lstat(name)
		retained, retainedErr := root.Stat(".")
		if err := errors.Join(entryErr, retainedErr); err != nil || entryAfter.Mode()&os.ModeSymlink != 0 ||
			!entryAfter.IsDir() || !retained.IsDir() || !os.SameFile(created, retained) || !os.SameFile(entryAfter, retained) {
			_ = root.Close()
			if err != nil {
				return nil, retainFailedStaging(staging, err)
			}
			return nil, retainFailedStaging(staging, errors.New("backup: staging directory identity mismatch"))
		}
		path := filepath.Join(parent.path, name)
		if err := parent.verifyPath(); err != nil {
			_ = root.Close()
			return nil, retainFailedStaging(staging, err)
		}
		directory := &retainedDirectory{path: path, root: root, identity: identity}
		staging.directory = directory
		if hooks.afterRootAdopted != nil {
			if err := hooks.afterRootAdopted(staging); err != nil {
				return nil, retainFailedStaging(staging, err)
			}
		}
		if err := directory.acquireSyncHandle(); err != nil {
			return nil, retainFailedStaging(staging, err)
		}
		witnessToken, err := persistentStagingWitnessIdentityToken(staging.creationWitness)
		if err != nil {
			return nil, retainFailedStaging(staging, err)
		}
		identityToken, err := persistentDirectoryIdentityToken(directory)
		if err != nil || witnessToken != identityToken {
			if err == nil {
				err = errors.New("backup: staging witness and retained root identity differ")
			}
			return nil, retainFailedStaging(staging, err)
		}
		staging.identityToken = witnessToken
		if err := syncRetainedDirectory(directory); err != nil {
			return nil, retainFailedStaging(staging, fmt.Errorf("backup: sync newly created staging directory: %w", err))
		}
		if hooks.afterChildSync != nil {
			if err := hooks.afterChildSync(staging); err != nil {
				return nil, retainFailedStaging(staging, err)
			}
		}
		if err := syncRetainedDirectory(parent); err != nil {
			return nil, retainFailedStaging(staging, fmt.Errorf("backup: sync staging parent after creation: %w", err))
		}
		if hooks.afterDirectoryDurable != nil {
			if err := hooks.afterDirectoryDurable(staging); err != nil {
				return nil, retainFailedStaging(staging, err)
			}
		}
		persistBinding := createResidueBinding
		if hooks.persistBinding != nil {
			persistBinding = hooks.persistBinding
		}
		if err := persistBinding(parent, staging); err != nil {
			return nil, retainFailedStaging(staging, err)
		}
		if hooks.afterBindingDurable != nil {
			if err := hooks.afterBindingDurable(staging); err != nil {
				return nil, retainFailedStaging(staging, err)
			}
		}
		return staging, nil
	}
	return nil, errors.New("backup: could not allocate a unique staging directory")
}

func closeStagingCreationWitness(staging *stagingDirectory) error {
	if staging == nil || staging.creationWitness == nil {
		return nil
	}
	witness := staging.creationWitness
	staging.creationWitness = nil
	return witness.Close()
}

func retainFailedStaging(staging *stagingDirectory, failures ...error) error {
	var directoryErr error
	if staging != nil && staging.directory != nil {
		directoryErr = staging.directory.Close()
	}
	return errors.Join(
		ErrCleanupResidual,
		errors.Join(failures...),
		directoryErr,
		closeStagingCreationWitness(staging),
		closeResidueLease(staging),
	)
}
