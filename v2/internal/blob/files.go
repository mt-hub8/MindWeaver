package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
)

func copyBounded(
	ctx context.Context,
	dst *os.File,
	digest hash.Hash,
	src io.Reader,
	limit int64,
	write func(*os.File, []byte) (int, error),
) (int64, error) {
	buffer := make([]byte, copyBufferSize)
	var total int64
	emptyReads := 0

	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}

		readSize := len(buffer)
		remaining := limit - total
		if remaining < int64(readSize) {
			readSize = int(remaining) + 1
		}
		n, readErr := src.Read(buffer[:readSize])
		if n < 0 || n > readSize {
			return total, fmt.Errorf("copy blob source: invalid Read count %d", n)
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if int64(n) > remaining {
			return total, ErrTooLarge
		}
		if n > 0 {
			emptyReads = 0
			if err := writeFull(dst, buffer[:n], write); err != nil {
				return total, fmt.Errorf("write blob staging file: %w", err)
			}
			_, _ = digest.Write(buffer[:n])
			total += int64(n)
		} else if readErr == nil {
			emptyReads++
			if emptyReads >= maxEmptyReads {
				return total, io.ErrNoProgress
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, fmt.Errorf("read blob source: %w", readErr)
		}
	}
}

func writeFull(dst *os.File, data []byte, write func(*os.File, []byte) (int, error)) error {
	for len(data) > 0 {
		n, err := write(dst, data)
		if n < 0 || n > len(data) {
			return fmt.Errorf("invalid staging Write count %d", n)
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func writeStagingFile(file *os.File, data []byte) (int, error) {
	return file.Write(data)
}

func syncStagingFile(file *os.File) error {
	return file.Sync()
}

func verifyObject(ctx context.Context, path, digest string, expectedSize int64) (os.FileInfo, error) {
	entry, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect existing blob: %w", err)
	}
	if !entry.Mode().IsRegular() || entry.Size() != expectedSize {
		return nil, fmt.Errorf("%w: existing object has unexpected type or size", ErrCorrupt)
	}

	file, err := openObjectForVerification(path)
	if err != nil {
		return nil, fmt.Errorf("open existing blob for verification: %w", err)
	}
	opened, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect opened blob for verification: %w", statErr)
	}
	if !opened.Mode().IsRegular() || opened.Size() != expectedSize || !os.SameFile(entry, opened) {
		_ = file.Close()
		return nil, fmt.Errorf("%w: existing object identity changed", ErrCorrupt)
	}
	if err := verifyFilePlatformInvariant(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	verifyErr := verifyOpenFile(ctx, file, digest, expectedSize)
	openedAfter, openedAfterErr := file.Stat()
	if openedAfterErr == nil {
		if !openedAfter.Mode().IsRegular() || openedAfter.Size() != expectedSize || !os.SameFile(opened, openedAfter) {
			openedAfterErr = fmt.Errorf("%w: existing object handle changed during verification", ErrCorrupt)
		} else if invariantErr := verifyFilePlatformInvariant(file); invariantErr != nil {
			openedAfterErr = invariantErr
		}
	} else {
		openedAfterErr = fmt.Errorf("reinspect opened blob handle: %w", openedAfterErr)
	}
	after, afterErr := os.Lstat(path)
	closeErr := file.Close()
	if verifyErr != nil || openedAfterErr != nil || afterErr != nil || closeErr != nil {
		if afterErr != nil {
			afterErr = fmt.Errorf("reinspect verified blob path: %w", afterErr)
		}
		return nil, errors.Join(verifyErr, openedAfterErr, afterErr, closeErr)
	}
	if !after.Mode().IsRegular() || !os.SameFile(opened, after) {
		return nil, fmt.Errorf("%w: verified object path was replaced", ErrCorrupt)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return openedAfter, nil
}

func verifyOpenFile(ctx context.Context, file *os.File, digest string, expectedSize int64) error {
	if ctx == nil {
		return errors.New("nil blob verification context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek blob for verification: %w", err)
	}
	hasher := sha256.New()
	buffer := make([]byte, copyBufferSize)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := file.Read(buffer)
		if n < 0 || n > len(buffer) {
			return fmt.Errorf("verify blob bytes: invalid Read count %d", n)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if n > 0 {
			_, _ = hasher.Write(buffer[:n])
			size += int64(n)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("verify blob bytes: %w", readErr)
		}
	}
	if size != expectedSize || hex.EncodeToString(hasher.Sum(nil)) != digest {
		return fmt.Errorf("%w: blob size or hash differs", ErrCorrupt)
	}
	return nil
}

func ensureRootDirectory(path string, syncDir func(string) error) error {
	parent := filepath.Dir(path)
	_, statErr := os.Lstat(path)
	if errors.Is(statErr, os.ErrNotExist) {
		if err := requireRealDirectory(parent); err != nil {
			return fmt.Errorf("blob store root parent must already exist: %w", err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return fmt.Errorf("create blob store root: %w", err)
		}
	} else if statErr != nil {
		return fmt.Errorf("inspect blob store root: %w", statErr)
	}
	if err := requireRealDirectory(path); err != nil {
		return err
	}
	// Always repeat the parent sync. A previous attempt may have created root
	// and then failed its flush; observing root on retry is not durability proof.
	if err := syncDir(parent); err != nil {
		return fmt.Errorf("sync blob store parent directory: %w", err)
	}
	return nil
}

func ensureDirectory(path, parent string, syncDir func(string) error) error {
	err := os.Mkdir(path, 0o700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create blob directory: %w", err)
	}
	if err := requireRealDirectory(path); err != nil {
		return err
	}
	// Sync even when the child already exists so retry closes a prior
	// mkdir-success/parent-sync-failure outcome.
	if err := syncDir(parent); err != nil {
		return fmt.Errorf("sync parent for blob directory: %w", err)
	}
	return nil
}

func requireRealDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect blob directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("blob path is not a real directory: %s", filepath.Base(path))
	}
	return nil
}

func syncAfterCleanup(directory string, removed int, cause error, syncDir func(string) error) error {
	if removed == 0 {
		return cause
	}
	if err := syncDir(directory); err != nil {
		return errors.Join(cause, fmt.Errorf("sync blob staging directory after cleanup: %w", err))
	}
	return cause
}
