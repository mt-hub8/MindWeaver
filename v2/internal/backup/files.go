package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func openRootRegularFile(root *retainedDirectory, relative string) (*os.File, os.FileInfo, error) {
	if root == nil || root.root == nil || !safeRelativePath(relative) {
		return nil, nil, errors.New("backup: unsafe root-relative artifact path")
	}
	if err := validateRootParents(root, relative); err != nil {
		return nil, nil, err
	}
	name := filepath.FromSlash(relative)
	before, err := root.root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() || before.Size() < 0 || before.Size() > maxArtifactBytes {
		return nil, nil, errors.New("backup: artifact is not a bounded direct regular file")
	}
	file, err := root.root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		_ = file.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errors.New("backup: artifact identity changed while opening")
	}
	after, err := root.root.Lstat(name)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() || !os.SameFile(after, opened) {
		_ = file.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errors.New("backup: artifact path changed while opening")
	}
	if err := validateRootParents(root, relative); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, opened, nil
}

func verifyOpenedRootFile(root *retainedDirectory, relative string, file *os.File, opened os.FileInfo) error {
	if err := validateRootParents(root, relative); err != nil {
		return err
	}
	currentFile, err := file.Stat()
	if err != nil {
		return err
	}
	currentPath, err := root.root.Lstat(filepath.FromSlash(relative))
	if err != nil {
		return err
	}
	if currentPath.Mode()&os.ModeSymlink != 0 || !currentPath.Mode().IsRegular() ||
		!currentFile.Mode().IsRegular() || currentFile.Size() != opened.Size() ||
		!os.SameFile(opened, currentFile) || !os.SameFile(currentPath, currentFile) {
		return errors.New("backup: artifact changed while open")
	}
	return nil
}

func validateRootParents(root *retainedDirectory, relative string) error {
	rootInfo, err := root.root.Stat(".")
	if err != nil {
		return err
	}
	if err := validateDirectoryBoundary(rootInfo, rootInfo); err != nil {
		return err
	}
	components := strings.Split(relative, "/")
	current := ""
	for _, component := range components[:len(components)-1] {
		if current == "" {
			current = component
		} else {
			current += "/" + component
		}
		info, err := root.root.Lstat(filepath.FromSlash(current))
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("backup: artifact parent is not a direct directory: %s", current)
		}
		if err := validateDirectoryBoundary(rootInfo, info); err != nil {
			return fmt.Errorf("backup: artifact parent crosses a filesystem boundary %s: %w", current, err)
		}
	}
	return nil
}

func syncRetainedDirectory(directory *retainedDirectory) error {
	if directory == nil || directory.root == nil || directory.syncHandle == nil {
		return errors.New("backup: retained directory is closed")
	}
	return directory.syncHandle.Sync()
}
