package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
)

func verifyRootArtifact(ctx context.Context, root *retainedDirectory, artifact Artifact) error {
	actual, err := inspectRootFile(ctx, root, artifact.Path, artifact.BlobID)
	if err != nil {
		return err
	}
	if actual.Size != artifact.Size || actual.SHA256 != artifact.SHA256 {
		return errors.New("size or SHA-256 mismatch")
	}
	return nil
}

func inspectRootFile(ctx context.Context, root *retainedDirectory, relative, blobID string) (Artifact, error) {
	artifact, _, err := inspectRootFileIdentity(ctx, root, relative, blobID)
	return artifact, err
}

// inspectRootFileIdentity hashes one bounded retained-root file and returns
// the exact filesystem identity observed throughout that hash pass. Callers
// may retain the FileInfo as a cheap final no-replacement/no-write witness.
func inspectRootFileIdentity(
	ctx context.Context,
	root *retainedDirectory,
	relative, blobID string,
) (Artifact, os.FileInfo, error) {
	if ctx == nil {
		return Artifact{}, nil, errors.New("backup: nil artifact inspection context")
	}
	file, info, err := openRootRegularFile(root, relative)
	if err != nil {
		return Artifact{}, nil, err
	}
	hasher := sha256.New()
	readLimit := info.Size() + 1
	written, copyErr := copyContext(ctx, hasher, io.LimitReader(file, readLimit))
	afterInfo, afterInfoErr := file.Stat()
	var mutationErr error
	if afterInfoErr == nil && (!afterInfo.ModTime().Equal(info.ModTime()) || afterInfo.Size() != info.Size() ||
		!os.SameFile(afterInfo, info)) {
		mutationErr = errors.New("backup: artifact changed while hashing")
	}
	stableErr := verifyOpenedRootFile(root, relative, file, info)
	closeErr := file.Close()
	if err := errors.Join(copyErr, afterInfoErr, mutationErr, stableErr, closeErr); err != nil {
		return Artifact{}, nil, err
	}
	if written != info.Size() {
		return Artifact{}, nil, errors.New("backup: artifact size changed while hashing")
	}
	return Artifact{
		Path: relative, Size: written, SHA256: hex.EncodeToString(hasher.Sum(nil)), BlobID: blobID,
	}, afterInfo, nil
}

// freezeQualifiedDatabaseArtifact binds product-level qualification to exact
// SQLite bytes. A retained identity witness stays open across the pre-hash,
// qualification, optional fault hook, and post-hash; only the pre-qualified
// artifact may become a manifest or restored-Vault commitment.
func freezeQualifiedDatabaseArtifact(
	ctx context.Context,
	root *retainedDirectory,
	qualify func() error,
	afterQualification func(string) error,
) (result Artifact, resultErr error) {
	if ctx == nil || root == nil || root.root == nil || qualify == nil {
		return Artifact{}, errors.New("backup: invalid qualified database commitment input")
	}
	witness, witnessInfo, err := openRootRegularFile(root, databasePath)
	if err != nil {
		return Artifact{}, fmt.Errorf("backup: retain database qualification identity: %w", err)
	}
	defer func() {
		resultErr = errors.Join(
			resultErr,
			wrapBackupError(
				verifyOpenedRootFile(root, databasePath, witness, witnessInfo),
				"backup: database qualification identity changed",
			),
			witness.Close(),
		)
	}()
	before, err := inspectRootFile(ctx, root, databasePath, "")
	if err != nil {
		return Artifact{}, fmt.Errorf("backup: hash database before qualification: %w", err)
	}
	if err := qualify(); err != nil {
		return Artifact{}, fmt.Errorf("backup: qualify committed database bytes: %w", err)
	}
	if afterQualification != nil {
		path := filepath.Join(root.path, filepath.FromSlash(databasePath))
		if err := afterQualification(path); err != nil {
			return Artifact{}, fmt.Errorf("backup: after database qualification hook: %w", err)
		}
	}
	after, err := inspectRootFile(ctx, root, databasePath, "")
	if err != nil {
		return Artifact{}, fmt.Errorf("backup: hash database after qualification: %w", err)
	}
	if before != after {
		return Artifact{}, errors.New("backup: database bytes changed across semantic qualification")
	}
	return before, nil
}

func copyOpenedBlob(
	ctx context.Context,
	source *os.File,
	destination *retainedDirectory,
	relative string,
	id blob.BlobID,
	remainingBackupBytes int64,
) (Artifact, error) {
	if !safeRelativePath(relative) {
		return Artifact{}, errors.New("backup: unsafe blob destination path")
	}
	if err := validateRootParents(destination, relative); err != nil {
		return Artifact{}, err
	}
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxArtifactBytes ||
		remainingBackupBytes < 0 || info.Size() > remainingBackupBytes {
		return Artifact{}, errors.New("source blob is not a bounded regular file")
	}
	file, err := destination.root.OpenFile(filepath.FromSlash(relative), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Artifact{}, err
	}
	hasher := sha256.New()
	reader := io.LimitReader(source, info.Size()+1)
	written, copyErr := copyContext(ctx, io.MultiWriter(file, hasher), reader)
	syncErr := file.Sync()
	closeErr := file.Close()
	digest := hex.EncodeToString(hasher.Sum(nil))
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return Artifact{}, err
	}
	if written != info.Size() || digest != id.String()[7:] {
		return Artifact{}, blob.ErrCorrupt
	}
	return Artifact{Path: relative, Size: written, SHA256: digest, BlobID: id.String()}, nil
}

func copyVerifiedArtifact(ctx context.Context, root *retainedDirectory, artifact Artifact, destination string) error {
	source, sourceInfo, err := openRootRegularFile(root, artifact.Path)
	if err != nil {
		return err
	}
	destinationFile, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = source.Close()
		return err
	}
	hasher := sha256.New()
	written, copyErr := copyContext(ctx, io.MultiWriter(destinationFile, hasher), io.LimitReader(source, artifact.Size+1))
	stableSourceErr := verifyOpenedRootFile(root, artifact.Path, source, sourceInfo)
	syncErr := destinationFile.Sync()
	closeDestinationErr := destinationFile.Close()
	closeSourceErr := source.Close()
	if err := errors.Join(copyErr, stableSourceErr, syncErr, closeDestinationErr, closeSourceErr); err != nil {
		return err
	}
	if written != artifact.Size || hex.EncodeToString(hasher.Sum(nil)) != artifact.SHA256 {
		return errors.New("artifact changed while restoring")
	}
	return nil
}

func copyContext(ctx context.Context, destination io.Writer, source io.Reader) (int64, error) {
	buffer := make([]byte, copyBufferBytes)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, readErr := source.Read(buffer)
		if n > 0 {
			written, writeErr := destination.Write(buffer[:n])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, readErr
		}
	}
}
