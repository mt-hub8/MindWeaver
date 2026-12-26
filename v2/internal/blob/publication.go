package blob

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (s *Store) publish(ctx context.Context, prepared *preparedImport) (bool, error) {
	lock := s.lockForDigest(prepared.digest)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := verifyPreparedSource(ctx, prepared); err != nil {
		return false, err
	}

	prefixDir := filepath.Join(s.objectsDir, prepared.digest[:2])
	if err := ensureDirectory(prefixDir, s.objectsDir, s.syncDir); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	destination := filepath.Join(prefixDir, prepared.digest[2:])

	if _, err := os.Lstat(destination); err == nil {
		if err := s.syncDir(prefixDir); err != nil {
			return false, publicationOutcomeUncertain(prepared, false,
				fmt.Errorf("sync existing blob object directory: %w", err))
		}
		if _, err := verifyObject(ctx, destination, prepared.digest, prepared.size); err != nil {
			return false, publicationOutcomeUncertain(prepared, false, err)
		}
		if err := verifyPreparedSourceIdentity(prepared); err != nil {
			return false, publicationOutcomeUncertain(prepared, false,
				fmt.Errorf("reverify deduplicated blob staging source: %w", err))
		}
		if err := ctx.Err(); err != nil {
			return false, publicationOutcomeUncertain(prepared, false, err)
		}
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect blob destination: %w", err)
	}

	if err := s.rename(prepared.stagingPath, destination); err != nil {
		// A second process may have published identical bytes between Lstat and
		// rename. Accept that race only after syncing and verifying the complete
		// destination. If the destination is our retained identity, the source
		// name must also have disappeared (or name a different identity) and the
		// file must still have exactly one link. Otherwise a hard link could be
		// mistaken for a completed rename.
		destinationState, stateErr := inspectPathIdentity(destination, prepared.original)
		if stateErr != nil {
			return false, publicationOutcomeUncertain(prepared, false,
				errors.Join(fmt.Errorf("publish blob: %w", err), stateErr))
		}
		if destinationState == pathIdentityAbsent {
			return false, fmt.Errorf("publish blob: %w", err)
		}

		var movedErr error
		if destinationState == pathIdentitySame {
			movedErr = provePreparedIdentityMoved(prepared, destination)
			if movedErr == nil {
				prepared.sourceMoved = true
			}
		}
		syncErr := s.syncDir(prefixDir)
		if syncErr != nil {
			syncErr = fmt.Errorf("sync concurrently published blob directory: %w", syncErr)
		}
		if movedErr != nil || syncErr != nil {
			return false, publicationOutcomeUncertain(prepared, false,
				errors.Join(fmt.Errorf("publish blob: %w", err), movedErr, syncErr))
		}
		if prepared.sourceMoved {
			if verifyErr := verifyPublishedPrepared(ctx, prepared, destination); verifyErr != nil {
				return false, publicationOutcomeUncertain(prepared, false,
					errors.Join(fmt.Errorf("publish blob: %w", err), verifyErr))
			}
			if closeErr := prepared.closeMovedSource(); closeErr != nil {
				return false, publicationOutcomeUncertain(prepared, false,
					errors.Join(fmt.Errorf("publish blob: %w", err), closeErr))
			}
		} else {
			if _, verifyErr := verifyObject(ctx, destination, prepared.digest, prepared.size); verifyErr != nil {
				return false, publicationOutcomeUncertain(prepared, false,
					errors.Join(fmt.Errorf("publish blob: %w", err), verifyErr))
			}
			if sourceErr := verifyPreparedSourceIdentity(prepared); sourceErr != nil {
				return false, publicationOutcomeUncertain(prepared, false,
					errors.Join(fmt.Errorf("publish blob: %w", err), sourceErr))
			}
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return false, publicationOutcomeUncertain(prepared, false,
				errors.Join(fmt.Errorf("publish blob: %w", err), contextErr))
		}
		// The bytes are durably usable, but a rename that returned an error
		// cannot prove which actor created the destination.
		return false, nil
	}
	// A successful no-replace rename is authoritative even if a subsequent
	// durability or verification step fails. Keep the destination for the
	// already-queued reference-aware GC candidate instead of deleting it as
	// staging during cleanup.
	prepared.sourceMoved = true

	if err := s.syncDir(prefixDir); err != nil {
		return true, publicationOutcomeUncertain(prepared, true,
			fmt.Errorf("sync blob object directory: %w", err))
	}
	if err := verifyPublishedPrepared(ctx, prepared, destination); err != nil {
		return true, publicationOutcomeUncertain(prepared, true,
			fmt.Errorf("verify published blob: %w", err))
	}
	if err := prepared.closeMovedSource(); err != nil {
		return true, publicationOutcomeUncertain(prepared, true, err)
	}
	if err := ctx.Err(); err != nil {
		return true, publicationOutcomeUncertain(prepared, true, err)
	}
	return true, nil
}

func publicationOutcomeUncertain(prepared *preparedImport, renamed bool, cause error) error {
	if cause == nil {
		return nil
	}
	return &PublicationOutcomeUncertainError{
		ID: prepared.id, Size: prepared.size, Renamed: renamed, Cause: cause,
	}
}

func verifyPreparedSource(ctx context.Context, prepared *preparedImport) error {
	if err := verifyPreparedSourceIdentity(prepared); err != nil {
		return err
	}
	if err := verifyOpenFile(ctx, prepared.file, prepared.digest, prepared.size); err != nil {
		return fmt.Errorf("verify prepared blob handle: %w", err)
	}
	if err := verifyPreparedSourceIdentity(prepared); err != nil {
		return fmt.Errorf("reinspect prepared blob after verification: %w", err)
	}
	return ctx.Err()
}

func verifyPreparedSourceIdentity(prepared *preparedImport) error {
	if prepared == nil || prepared.file == nil || prepared.original == nil {
		return fmt.Errorf("%w: prepared blob identity is unavailable", ErrCorrupt)
	}
	current, err := prepared.file.Stat()
	if err != nil {
		return fmt.Errorf("inspect prepared blob handle: %w", err)
	}
	if !current.Mode().IsRegular() || current.Size() != prepared.size || !os.SameFile(current, prepared.original) {
		return fmt.Errorf("%w: prepared blob identity or size changed", ErrCorrupt)
	}
	if err := verifyFilePlatformInvariant(prepared.file); err != nil {
		return err
	}
	state, err := inspectPathIdentity(prepared.stagingPath, current)
	if err != nil {
		return fmt.Errorf("inspect prepared blob staging name: %w", err)
	}
	if state != pathIdentitySame {
		return fmt.Errorf("%w: prepared blob staging name was replaced", ErrCorrupt)
	}
	return nil
}

type pathIdentityState uint8

const (
	pathIdentityAbsent pathIdentityState = iota
	pathIdentitySame
	pathIdentityDifferent
)

func inspectPathIdentity(path string, expected os.FileInfo) (pathIdentityState, error) {
	if expected == nil {
		return pathIdentityDifferent, fmt.Errorf("%w: expected blob identity is unavailable", ErrCorrupt)
	}
	entry, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return pathIdentityAbsent, nil
	}
	if err != nil {
		return pathIdentityDifferent, fmt.Errorf("inspect blob path identity: %w", err)
	}
	if entry.Mode().IsRegular() && os.SameFile(entry, expected) {
		return pathIdentitySame, nil
	}
	return pathIdentityDifferent, nil
}

func provePreparedIdentityMoved(prepared *preparedImport, destination string) error {
	if prepared == nil || prepared.file == nil || prepared.original == nil {
		return fmt.Errorf("%w: moved blob identity is unavailable", ErrCorrupt)
	}
	current, err := prepared.file.Stat()
	if err != nil {
		return fmt.Errorf("inspect possibly moved blob handle: %w", err)
	}
	if !current.Mode().IsRegular() || current.Size() != prepared.size || !os.SameFile(prepared.original, current) {
		return fmt.Errorf("%w: possibly moved blob identity or size differs", ErrCorrupt)
	}
	if err := verifyFilePlatformInvariant(prepared.file); err != nil {
		return err
	}
	destinationState, err := inspectPathIdentity(destination, current)
	if err != nil {
		return err
	}
	if destinationState != pathIdentitySame {
		return fmt.Errorf("%w: destination does not name the retained blob identity", ErrCorrupt)
	}
	stagingState, err := inspectPathIdentity(prepared.stagingPath, current)
	if err != nil {
		return err
	}
	if stagingState == pathIdentitySame {
		return fmt.Errorf("%w: staging and destination are hard links to one blob identity", ErrCorrupt)
	}
	return nil
}

func verifyPublishedPrepared(ctx context.Context, prepared *preparedImport, destination string) error {
	current, err := prepared.file.Stat()
	if err != nil {
		return fmt.Errorf("inspect published blob handle: %w", err)
	}
	if !current.Mode().IsRegular() || current.Size() != prepared.size || !os.SameFile(prepared.original, current) {
		return fmt.Errorf("%w: published destination identity differs", ErrCorrupt)
	}
	if err := verifyFilePlatformInvariant(prepared.file); err != nil {
		return err
	}
	if err := provePublishedNames(prepared, destination, current); err != nil {
		return err
	}
	if err := verifyOpenFile(ctx, prepared.file, prepared.digest, prepared.size); err != nil {
		return err
	}
	current, err = prepared.file.Stat()
	if err != nil {
		return fmt.Errorf("reinspect published blob handle: %w", err)
	}
	if !current.Mode().IsRegular() || current.Size() != prepared.size || !os.SameFile(prepared.original, current) {
		return fmt.Errorf("%w: published destination changed during verification", ErrCorrupt)
	}
	if err := verifyFilePlatformInvariant(prepared.file); err != nil {
		return err
	}
	if err := provePublishedNames(prepared, destination, current); err != nil {
		return err
	}
	return ctx.Err()
}

func provePublishedNames(prepared *preparedImport, destination string, current os.FileInfo) error {
	destinationState, err := inspectPathIdentity(destination, current)
	if err != nil {
		return fmt.Errorf("inspect published destination identity: %w", err)
	}
	if destinationState != pathIdentitySame {
		return fmt.Errorf("%w: published destination does not name the retained identity", ErrCorrupt)
	}
	stagingState, err := inspectPathIdentity(prepared.stagingPath, current)
	if err != nil {
		return fmt.Errorf("inspect former staging identity: %w", err)
	}
	if stagingState == pathIdentitySame {
		return fmt.Errorf("%w: published blob still has its staging hard link", ErrCorrupt)
	}
	return nil
}

// closeMovedSource releases the DELETE-capable identity handle before the
// per-digest publication lock is released. This lets a serialized dedupe
// verifier open the destination without weakening Windows sharing semantics.
func (prepared *preparedImport) closeMovedSource() error {
	if prepared.file == nil || !prepared.sourceMoved {
		return nil
	}
	closeErr := prepared.file.Close()
	prepared.file = nil
	syncErr := prepared.store.syncDir(prepared.store.stagingDir)
	prepared.stagingPath = ""
	if closeErr != nil {
		closeErr = fmt.Errorf("close published blob identity: %w", closeErr)
	}
	if syncErr != nil {
		syncErr = fmt.Errorf("sync blob staging directory after publication: %w", syncErr)
	}
	return errors.Join(closeErr, syncErr)
}
