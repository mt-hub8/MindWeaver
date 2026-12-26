package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type publicationResult struct{ stagingConsumed bool }

type publicationHooks struct {
	afterOverlapCheck                         func(*destinationTarget) error
	validateCreateDestination                 func(*retainedDirectory) error
	validateRestoreDestination                func(*retainedDirectory) error
	afterCreateQualificationBeforeCommitment  func(string) error
	beforeRestoreQualification                func(string) error
	afterRestoreQualificationBeforeCommitment func(string) error
	afterStagingCloseBeforeRename             func(string) error
	syncParent                                func(*retainedDirectory) error
	afterSyncFailure                          func() error
}

type publicationVerifier func(context.Context, *retainedDirectory) error

type publicationAttempt struct {
	sourceName string
	expected   directoryIdentity
	ctx        context.Context
	verify     publicationVerifier
	hooks      publicationHooks
}

func verifyBackupPublicationRoot(ctx context.Context, root *retainedDirectory, expected Manifest) error {
	if ctx == nil {
		return errors.New("backup: nil backup publication context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	persisted, err := readManifestRoot(ctx, root, manifestFileName)
	if err != nil {
		return fmt.Errorf("backup: read committed manifest: %w", err)
	}
	if !manifestsEqual(persisted, expected) {
		return errors.New("backup: published manifest differs from committed manifest")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return verifyBackupTreeRoot(ctx, root, expected)
}

func publishPreparedDirectory(
	ctx context.Context,
	staging *stagingDirectory,
	target *destinationTarget,
	verify publicationVerifier,
	hooks publicationHooks,
) (publicationResult, error) {
	if staging == nil || staging.directory == nil || target == nil || target.parent == nil {
		return publicationResult{}, errors.New("backup: invalid prepared publication")
	}
	if ctx == nil || verify == nil {
		return publicationResult{}, errors.New("backup: publication requires context and content verifier")
	}
	if err := ctx.Err(); err != nil {
		return publicationResult{}, err
	}
	expected := staging.directory.identity
	if err := target.parent.acquireSyncHandle(); err != nil {
		return publicationResult{}, fmt.Errorf("backup: acquire publication parent sync capability: %w", err)
	}
	if err := staging.directory.verifyPath(); err != nil {
		return publicationResult{}, fmt.Errorf("backup: staging directory changed before publication: %w", err)
	}
	if staging.destinationName != target.finalName {
		return publicationResult{}, errors.New("backup: staging receipt destination differs from publication target")
	}
	if err := staging.directory.Close(); err != nil {
		return publicationResult{}, fmt.Errorf("backup: close staged directory before publication: %w", err)
	}
	if err := closeStagingCreationWitness(staging); err != nil {
		return publicationResult{}, fmt.Errorf("backup: close staging creation witness before publication: %w", err)
	}
	if hooks.afterStagingCloseBeforeRename != nil {
		if err := hooks.afterStagingCloseBeforeRename(staging.directory.path); err != nil {
			return publicationResult{}, fmt.Errorf("backup: publication hook: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return publicationResult{}, err
	}
	if _, err := verifyLeafIdentity(target.parent, staging.name, expected); err != nil {
		return publicationResult{}, errors.Join(
			ErrPublicationUncertain,
			fmt.Errorf("backup: staging identity changed before atomic publication: %w", err),
		)
	}
	publication, err := publishDirectory(
		staging.directory.path,
		target.finalPath,
		target.parent,
		target.finalName,
		publicationAttempt{
			sourceName: staging.name,
			expected:   expected,
			ctx:        ctx,
			verify:     verify,
			hooks:      hooks,
		},
	)
	if err != nil {
		return publication, err
	}
	if !publication.stagingConsumed {
		return publication, errors.New("backup: successful publication did not consume staging")
	}
	if err := removeResidueReceipt(target.parent, staging); err != nil {
		return publication, errors.Join(ErrCleanupResidual, fmt.Errorf("backup: remove published receipt: %w", err))
	}
	return publication, nil
}

func verifyLeafIdentity(parent *retainedDirectory, name string, expected directoryIdentity) (os.FileInfo, error) {
	if parent == nil || parent.root == nil || expected.info == nil {
		return nil, errors.New("backup: invalid retained leaf identity")
	}
	parentInfo, err := parent.root.Stat(".")
	if err != nil {
		return nil, err
	}
	current, err := parent.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if current.Mode()&os.ModeSymlink != 0 || !current.IsDir() || !os.SameFile(current, expected.info) {
		return nil, errors.New("backup: directory leaf identity mismatch")
	}
	if err := validateDirectoryBoundary(parentInfo, current); err != nil {
		return nil, err
	}
	return current, nil
}

func openExpectedDirectory(parent *retainedDirectory, name string, expected directoryIdentity) (*retainedDirectory, error) {
	if _, err := verifyLeafIdentity(parent, name, expected); err != nil {
		return nil, err
	}
	parentInfo, err := parent.root.Stat(".")
	if err != nil {
		return nil, err
	}
	root, err := parent.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	retained, retainedErr := root.Stat(".")
	after, afterErr := parent.root.Lstat(name)
	if err := errors.Join(retainedErr, afterErr); err != nil || retained.Mode()&os.ModeSymlink != 0 ||
		!retained.IsDir() || after.Mode()&os.ModeSymlink != 0 || !after.IsDir() ||
		!os.SameFile(retained, expected.info) || !os.SameFile(after, expected.info) {
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("backup: directory leaf changed while retaining it")
	}
	if err := errors.Join(
		validateDirectoryBoundary(parentInfo, retained),
		validateDirectoryBoundary(parentInfo, after),
	); err != nil {
		_ = root.Close()
		return nil, err
	}
	return &retainedDirectory{
		path: filepath.Join(parent.path, name), root: root,
		identity: expected,
	}, nil
}

func retainUncertainLeaf(parent *retainedDirectory, name string, expected directoryIdentity) error {
	if _, err := verifyLeafIdentity(parent, name, expected); err != nil {
		return errors.Join(ErrCleanupResidual, ErrCleanupIdentityLost, err)
	}
	// os.Root has no identity-bound unlink/rmdir operation. Even an empty leaf
	// can be swapped after the check above, so retain it for explicit operator
	// cleanup rather than deleting an attacker-selected name.
	return ErrCleanupResidual
}
