package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func verifyExactRestoredVaultTreeRoot(ctx context.Context, root *retainedDirectory, blobs []Artifact) error {
	if ctx == nil {
		return errors.New("backup: nil restored Vault exact-tree context")
	}
	remainingFiles, remainingDirectories, err := expectedRestoredVaultTree(ctx, blobs)
	if err != nil {
		return err
	}
	return verifyExpectedTreeRoot(ctx, root, remainingFiles, remainingDirectories, "restored Vault")
}

func expectedRestoredVaultTree(ctx context.Context, blobs []Artifact) (map[string]bool, map[string]struct{}, error) {
	if ctx == nil {
		return nil, nil, errors.New("backup: nil restored tree commitment context")
	}
	if len(blobs) > maxBackupArtifacts-1 {
		return nil, nil, fmt.Errorf("backup artifact count exceeds limit %d", maxBackupArtifacts)
	}
	remainingFiles := make(map[string]bool, len(blobs)+2)
	remainingFiles[vaultLockFileName] = true
	remainingFiles[databasePath] = false
	remainingDirectories := map[string]struct{}{
		".":                    {},
		"data":                 {},
		"blobs":                {},
		"blobs/objects":        {},
		"blobs/objects/sha256": {},
		"blobs/staging":        {},
	}
	for _, artifact := range blobs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		remainingFiles[artifact.Path] = false
		for directory := filepath.ToSlash(filepath.Dir(filepath.FromSlash(artifact.Path))); directory != "."; directory = filepath.ToSlash(filepath.Dir(filepath.FromSlash(directory))) {
			remainingDirectories[directory] = struct{}{}
		}
	}
	return remainingFiles, remainingDirectories, nil
}

type exactTreeDirectory struct {
	relative  string
	file      *os.File
	identity  os.FileInfo
	depth     int
	pending   []os.DirEntry
	exhausted bool
}

// verifyExpectedTreeRoot walks only through the retained os.Root. It never
// asks fs.WalkDir to materialize and sort a whole hostile directory: every
// directory is consumed in fixed batches, and the expected shape bounds both
// the open-directory stack and the total number of visited entries.
func verifyExpectedTreeRoot(
	ctx context.Context,
	root *retainedDirectory,
	remainingFiles map[string]bool,
	remainingDirectories map[string]struct{},
	label string,
) error {
	return walkExpectedTreeRoot(ctx, root, remainingFiles, remainingDirectories, label, nil)
}

type expectedDirectoryVisitor func(context.Context, *retainedDirectory, string, os.FileInfo) error

func walkExpectedTreeRoot(
	ctx context.Context,
	root *retainedDirectory,
	remainingFiles map[string]bool,
	remainingDirectories map[string]struct{},
	label string,
	visitDirectoryPostOrder expectedDirectoryVisitor,
) (resultErr error) {
	if ctx == nil {
		return errors.New("backup: nil exact-tree context")
	}
	if root == nil || root.root == nil {
		return errors.New("backup: nil exact-tree root")
	}
	expectedEntries := len(remainingFiles) + len(remainingDirectories)
	if expectedEntries < 1 || expectedEntries > maxExactTreeEntries {
		return fmt.Errorf("backup: %s entry count is outside the supported bound", label)
	}
	if _, ok := remainingDirectories["."]; !ok {
		return fmt.Errorf("backup: %s commitment omits its root", label)
	}
	rootInfo, err := root.root.Stat(".")
	if err != nil {
		return err
	}
	if err := validateDirectoryBoundary(rootInfo, rootInfo); err != nil {
		return err
	}
	rootDirectory, err := openExactTreeDirectory(root, rootInfo, ".")
	if err != nil {
		return fmt.Errorf("backup: open retained %s root: %w", label, err)
	}
	delete(remainingDirectories, ".")
	visited := 1
	stack := []*exactTreeDirectory{rootDirectory}
	defer func() {
		for _, directory := range stack {
			if directory.file != nil {
				resultErr = errors.Join(resultErr, directory.file.Close())
			}
		}
	}()

	for len(stack) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := stack[len(stack)-1]
		entry, hasEntry, readErr := nextExactTreeEntry(current)
		if readErr != nil {
			return fmt.Errorf("backup: read %s directory %s: %w", label, current.relative, readErr)
		}
		if !hasEntry {
			if visitDirectoryPostOrder != nil {
				if err := visitDirectoryPostOrder(ctx, root, current.relative, current.identity); err != nil {
					return fmt.Errorf("backup: visit %s directory %s: %w", label, current.relative, err)
				}
			}
			stack = stack[:len(stack)-1]
			if err := closeExactTreeDirectory(root, rootInfo, current); err != nil {
				return fmt.Errorf("backup: %s directory changed while reading %s: %w", label, current.relative, err)
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relative := filepath.ToSlash(filepath.Join(filepath.FromSlash(current.relative), entry.Name()))
		if current.relative == "." {
			relative = filepath.ToSlash(entry.Name())
		}
		info, err := root.root.Lstat(filepath.FromSlash(relative))
		if err != nil {
			return fmt.Errorf("backup: inspect %s entry %s: %w", label, relative, err)
		}
		if entry.Type()&os.ModeSymlink != 0 || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("backup: untrusted link in %s: %s", label, relative)
		}
		if info.IsDir() {
			if _, ok := remainingDirectories[relative]; !ok {
				if label == "backup tree" {
					return fmt.Errorf("backup: unlisted directory in backup tree: %s", relative)
				}
				return fmt.Errorf("backup: unexpected directory in %s: %s", label, relative)
			}
			if current.depth >= maxExactTreeDepth {
				return fmt.Errorf("backup: %s exceeds directory depth limit %d", label, maxExactTreeDepth)
			}
			visited++
			if visited > expectedEntries || visited > maxExactTreeEntries {
				return fmt.Errorf("backup: %s traversal exceeded its committed entry bound", label)
			}
			delete(remainingDirectories, relative)
			child, err := openExactTreeDirectory(root, rootInfo, relative)
			if err != nil {
				return fmt.Errorf("backup: open %s directory %s: %w", label, relative, err)
			}
			stack = append(stack, child)
			continue
		}
		requireEmpty, ok := remainingFiles[relative]
		if !ok {
			if label == "backup tree" {
				return fmt.Errorf("backup: unlisted artifact in backup tree: %s", relative)
			}
			return fmt.Errorf("backup: unexpected file in %s: %s", label, relative)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup: non-regular file in %s: %s", label, relative)
		}
		visited++
		if visited > expectedEntries || visited > maxExactTreeEntries {
			return fmt.Errorf("backup: %s traversal exceeded its committed entry bound", label)
		}
		delete(remainingFiles, relative)
		if requireEmpty {
			file, openedInfo, err := openRootRegularFile(root, relative)
			if err != nil {
				return err
			}
			stableErr := verifyOpenedRootFile(root, relative, file, openedInfo)
			closeErr := file.Close()
			if err := errors.Join(stableErr, closeErr); err != nil {
				return err
			}
			if openedInfo.Size() != 0 {
				return fmt.Errorf("backup: required empty file in %s is not empty: %s", label, relative)
			}
		}
	}
	if len(remainingDirectories) != 0 || len(remainingFiles) != 0 || visited != expectedEntries {
		return fmt.Errorf("backup: %s is missing a required artifact or directory", label)
	}
	return nil
}

func openExactTreeDirectory(root *retainedDirectory, rootInfo os.FileInfo, relative string) (*exactTreeDirectory, error) {
	path := filepath.FromSlash(relative)
	before, err := root.root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.IsDir() {
		return nil, errors.New("backup: expected retained directory")
	}
	if err := validateDirectoryBoundary(rootInfo, before); err != nil {
		return nil, err
	}
	file, err := root.root.Open(path)
	if err != nil {
		return nil, err
	}
	opened, openedErr := file.Stat()
	after, afterErr := root.root.Lstat(path)
	if err := errors.Join(openedErr, afterErr); err != nil ||
		opened.Mode()&os.ModeSymlink != 0 || !opened.IsDir() ||
		after.Mode()&os.ModeSymlink != 0 || !after.IsDir() ||
		!os.SameFile(before, opened) || !os.SameFile(opened, after) {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("backup: retained directory identity changed while opening")
	}
	if err := errors.Join(validateDirectoryBoundary(rootInfo, opened), validateDirectoryBoundary(rootInfo, after)); err != nil {
		_ = file.Close()
		return nil, err
	}
	depth := 0
	if relative != "." {
		depth = strings.Count(filepath.ToSlash(relative), "/") + 1
	}
	return &exactTreeDirectory{relative: relative, file: file, identity: opened, depth: depth}, nil
}

func nextExactTreeEntry(directory *exactTreeDirectory) (os.DirEntry, bool, error) {
	if directory == nil || directory.file == nil {
		return nil, false, errors.New("backup: invalid exact-tree cursor")
	}
	for len(directory.pending) == 0 && !directory.exhausted {
		entries, err := directory.file.ReadDir(directoryReadBatch)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		directory.pending = entries
		directory.exhausted = errors.Is(err, io.EOF)
		if len(entries) == 0 && !directory.exhausted {
			return nil, false, errors.New("backup: zero-progress exact-tree directory read")
		}
	}
	if len(directory.pending) == 0 {
		return nil, false, nil
	}
	entry := directory.pending[0]
	directory.pending[0] = nil
	directory.pending = directory.pending[1:]
	return entry, true, nil
}

func closeExactTreeDirectory(root *retainedDirectory, rootInfo os.FileInfo, directory *exactTreeDirectory) error {
	after, pathErr := root.root.Lstat(filepath.FromSlash(directory.relative))
	var identityErr error
	if pathErr == nil && (after.Mode()&os.ModeSymlink != 0 || !after.IsDir() ||
		!os.SameFile(after, directory.identity)) {
		identityErr = errors.New("backup: retained directory identity changed after reading")
	}
	boundaryErr := error(nil)
	if pathErr == nil {
		boundaryErr = validateDirectoryBoundary(rootInfo, after)
	}
	closeErr := directory.file.Close()
	directory.file = nil
	return errors.Join(pathErr, identityErr, boundaryErr, closeErr)
}

func verifyBackupTreeRoot(ctx context.Context, root *retainedDirectory, manifest Manifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyRootArtifact(ctx, root, manifest.Database); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	for _, artifact := range manifest.Blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verifyRootArtifact(ctx, root, artifact); err != nil {
			return fmt.Errorf("blob %s: %w", artifact.BlobID, err)
		}
	}
	return verifyExactTreeRoot(ctx, root, manifest)
}

func verifyExactTreeRoot(ctx context.Context, root *retainedDirectory, manifest Manifest) error {
	if ctx == nil {
		return errors.New("backup: nil backup exact-tree context")
	}
	remainingFiles, remainingDirectories, err := expectedBackupTree(ctx, manifest)
	if err != nil {
		return err
	}
	return verifyExpectedTreeRoot(ctx, root, remainingFiles, remainingDirectories, "backup tree")
}

func expectedBackupTree(ctx context.Context, manifest Manifest) (map[string]bool, map[string]struct{}, error) {
	if ctx == nil {
		return nil, nil, errors.New("backup: nil backup tree commitment context")
	}
	if len(manifest.Blobs) > maxBackupArtifacts-1 {
		return nil, nil, fmt.Errorf("backup artifact count exceeds limit %d", maxBackupArtifacts)
	}
	remainingFiles := make(map[string]bool, len(manifest.Blobs)+2)
	remainingFiles[manifestFileName] = false
	remainingFiles[manifest.Database.Path] = false
	remainingDirectories := map[string]struct{}{".": {}}
	addParents := func(relative string) {
		for directory := filepath.ToSlash(filepath.Dir(filepath.FromSlash(relative))); directory != "."; directory = filepath.ToSlash(filepath.Dir(filepath.FromSlash(directory))) {
			remainingDirectories[directory] = struct{}{}
		}
	}
	addParents(manifestFileName)
	addParents(manifest.Database.Path)
	for _, artifact := range manifest.Blobs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		remainingFiles[artifact.Path] = false
		addParents(artifact.Path)
	}
	return remainingFiles, remainingDirectories, nil
}

func syncBackupTreeDirectoriesRoot(ctx context.Context, root *retainedDirectory, manifest Manifest) error {
	files, directories, err := expectedBackupTree(ctx, manifest)
	if err != nil {
		return err
	}
	return syncExpectedTreeDirectoriesRoot(ctx, root, files, directories, "backup tree")
}

func syncRestoredTreeDirectoriesRoot(ctx context.Context, root *retainedDirectory, blobs []Artifact) error {
	files, directories, err := expectedRestoredVaultTree(ctx, blobs)
	if err != nil {
		return err
	}
	return syncExpectedTreeDirectoriesRoot(ctx, root, files, directories, "restored Vault")
}

func syncExpectedTreeDirectoriesRoot(
	ctx context.Context,
	root *retainedDirectory,
	files map[string]bool,
	directories map[string]struct{},
	label string,
) error {
	if ctx == nil {
		return errors.New("backup: nil tree sync context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.acquireSyncHandle(); err != nil {
		return fmt.Errorf("backup: acquire tree root sync capability: %w", err)
	}
	return walkExpectedTreeRoot(ctx, root, files, directories, label, syncExpectedDirectory)
}

func syncExpectedDirectory(
	ctx context.Context,
	root *retainedDirectory,
	relative string,
	expected os.FileInfo,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rootInfo, err := root.root.Stat(".")
	if err != nil {
		return err
	}
	before, err := root.root.Lstat(filepath.FromSlash(relative))
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.IsDir() || !os.SameFile(before, expected) {
		return fmt.Errorf("backup: staged directory identity changed before sync: %s", relative)
	}
	if err := validateDirectoryBoundary(rootInfo, before); err != nil {
		return fmt.Errorf("backup: staged directory crosses a filesystem boundary %s: %w", relative, err)
	}
	if relative == "." {
		if err := syncRetainedDirectory(root); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		after, err := root.root.Stat(".")
		if err != nil || !after.IsDir() || !os.SameFile(after, expected) {
			if err != nil {
				return err
			}
			return errors.New("backup: staged root identity changed after sync")
		}
		return validateDirectoryBoundary(rootInfo, after)
	}

	absolute := filepath.Join(root.path, filepath.FromSlash(relative))
	current, err := os.Lstat(absolute)
	if err != nil {
		return err
	}
	if current.Mode()&os.ModeSymlink != 0 || !current.IsDir() || !os.SameFile(expected, current) {
		return fmt.Errorf("backup: staged directory path identity changed: %s", relative)
	}
	handle, err := openDirectorySyncHandle(absolute)
	if err != nil {
		return err
	}
	handleInfo, statErr := handle.Stat()
	after, afterErr := root.root.Lstat(filepath.FromSlash(relative))
	if joined := errors.Join(statErr, afterErr); joined != nil || !handleInfo.IsDir() ||
		after.Mode()&os.ModeSymlink != 0 || !after.IsDir() ||
		!os.SameFile(expected, handleInfo) || !os.SameFile(after, handleInfo) {
		if joined == nil {
			joined = errors.New("backup: staged directory sync handle identity mismatch")
		}
		return errors.Join(joined, handle.Close())
	}
	syncErr := handle.Sync()
	closeErr := handle.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	final, err := root.root.Lstat(filepath.FromSlash(relative))
	if err != nil || final.Mode()&os.ModeSymlink != 0 || !final.IsDir() || !os.SameFile(final, expected) {
		if err != nil {
			return err
		}
		return errors.New("backup: staged directory identity changed after sync")
	}
	return validateDirectoryBoundary(rootInfo, final)
}
