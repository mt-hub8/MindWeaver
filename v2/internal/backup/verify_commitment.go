package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
)

func captureRootArtifactIdentities(
	ctx context.Context,
	root *retainedDirectory,
	artifacts []Artifact,
) ([]os.FileInfo, error) {
	identities := make([]os.FileInfo, len(artifacts))
	for index, artifact := range artifacts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, info, err := openRootRegularFile(root, artifact.Path)
		if err != nil {
			return nil, err
		}
		stableErr := verifyOpenedRootFile(root, artifact.Path, file, info)
		closeErr := file.Close()
		if err := errors.Join(stableErr, closeErr); err != nil {
			return nil, err
		}
		if info.Size() != artifact.Size {
			return nil, errors.New("backup: artifact size differs from manifest before verification")
		}
		identities[index] = info
	}
	return identities, nil
}

func validateManifestEquality(expected, actual Manifest) error {
	if expected.FormatVersion != actual.FormatVersion || expected.SchemaVersion != actual.SchemaVersion ||
		expected.CreatedAtUnixMicros != actual.CreatedAtUnixMicros || expected.Database != actual.Database ||
		len(expected.Blobs) != len(actual.Blobs) {
		return errors.New("backup: manifest commitment changed across verification")
	}
	for index := range expected.Blobs {
		if expected.Blobs[index] != actual.Blobs[index] {
			return errors.New("backup: manifest commitment changed across verification")
		}
	}
	return nil
}

func verifyFinalSourceCommitment(
	ctx context.Context,
	root *retainedDirectory,
	manifest Manifest,
	manifestWire []byte,
	manifestWitness *os.File,
	manifestInfo os.FileInfo,
	databaseWitness *os.File,
	databaseInfo os.FileInfo,
	databaseHashedInfo os.FileInfo,
	blobInitialInfos, blobHashedInfos []os.FileInfo,
) error {
	if ctx == nil || root == nil || root.root == nil || manifestWitness == nil || databaseWitness == nil ||
		manifestInfo == nil || databaseInfo == nil || databaseHashedInfo == nil ||
		len(blobInitialInfos) != len(manifest.Blobs) || len(blobHashedInfos) != len(manifest.Blobs) {
		return errors.New("backup: invalid final source commitment input")
	}
	finalManifest, finalWire, err := readManifestWireRoot(ctx, root, manifestFileName)
	if err != nil {
		return err
	}
	if !bytes.Equal(finalWire, manifestWire) {
		return errors.New("backup: manifest bytes changed before verification completed")
	}
	if err := validateManifestEquality(manifest, finalManifest); err != nil {
		return err
	}
	if err := verifyOpenFileSnapshot(root, manifestFileName, manifestWitness, manifestInfo); err != nil {
		return err
	}
	if !os.SameFile(databaseInfo, databaseHashedInfo) ||
		!databaseInfo.ModTime().Equal(databaseHashedInfo.ModTime()) {
		return errors.New("backup: database changed before final source verification")
	}
	if err := verifyOpenFileSnapshot(root, databasePath, databaseWitness, databaseHashedInfo); err != nil {
		return err
	}
	for index, artifact := range manifest.Blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verifyRootArtifactSnapshot(
			root,
			artifact,
			blobInitialInfos[index],
			blobHashedInfos[index],
		); err != nil {
			return err
		}
	}
	if err := verifyExactTreeRoot(ctx, root, manifest); err != nil {
		return err
	}
	if err := verifyOpenFileSnapshot(root, manifestFileName, manifestWitness, manifestInfo); err != nil {
		return err
	}
	if err := verifyOpenFileSnapshot(root, databasePath, databaseWitness, databaseHashedInfo); err != nil {
		return err
	}
	return root.verifyPath()
}

func verifyOpenFileSnapshot(
	root *retainedDirectory,
	relative string,
	file *os.File,
	expected os.FileInfo,
) error {
	if file == nil || expected == nil {
		return errors.New("backup: missing retained artifact snapshot")
	}
	current, err := file.Stat()
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || current.Size() != expected.Size() ||
		!current.ModTime().Equal(expected.ModTime()) || !os.SameFile(current, expected) {
		return errors.New("backup: retained artifact changed after hashing")
	}
	return verifyOpenedRootFile(root, relative, file, expected)
}

func verifyRootArtifactSnapshot(
	root *retainedDirectory,
	artifact Artifact,
	initial, hashed os.FileInfo,
) error {
	if initial == nil || hashed == nil || !os.SameFile(initial, hashed) ||
		initial.Size() != artifact.Size || hashed.Size() != artifact.Size ||
		!initial.ModTime().Equal(hashed.ModTime()) {
		return errors.New("backup: artifact changed across verification")
	}
	file, current, err := openRootRegularFile(root, artifact.Path)
	if err != nil {
		return err
	}
	stableErr := verifyOpenedRootFile(root, artifact.Path, file, current)
	closeErr := file.Close()
	if err := errors.Join(stableErr, closeErr); err != nil {
		return err
	}
	if !os.SameFile(initial, current) || !os.SameFile(hashed, current) ||
		current.Size() != artifact.Size || !current.ModTime().Equal(hashed.ModTime()) {
		return errors.New("backup: artifact changed after hashing")
	}
	return nil
}

func manifestAggregateBytes(manifest Manifest) (int64, error) {
	if err := validateManifest(manifest); err != nil {
		return 0, err
	}
	total := manifest.Database.Size
	for _, artifact := range manifest.Blobs {
		if artifact.Size > maxBackupBytes-total {
			return 0, errors.New("backup: aggregate bytes exceed verification limit")
		}
		total += artifact.Size
	}
	return total, nil
}
