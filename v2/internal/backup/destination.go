package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
)

// retainedDirectory turns a validated path into an object-capability boundary.
// root is always the read/identity capability. syncHandle is nil unless a
// mutating destination, staging, sync, or publication path explicitly upgrades
// the capability and verifies that both handles retain the same directory.
// path remains only for APIs that cannot accept an os.Root.
type retainedDirectory struct {
	path               string
	root               *os.Root
	syncHandle         *os.File
	namespaceWitnesses []*os.File
	identity           directoryIdentity
}

type directoryIdentity struct{ info os.FileInfo }

type destinationTarget struct {
	finalPath string
	finalName string
	parent    *retainedDirectory
}

func (c *Coordinator) rejectActiveVaultOverlap(target *destinationTarget) error {
	if c == nil || c.activeVault == nil || c.activeVault.root == nil || c.activeVault.identity.info == nil {
		return errors.New("backup: active Vault identity is unavailable")
	}
	if target == nil || target.parent == nil || target.parent.root == nil || target.finalName == "" {
		return errors.New("backup: destination capability is unavailable")
	}
	if err := c.activeVault.verifyPath(); err != nil {
		return errors.Join(
			ErrActiveVaultOverlap,
			fmt.Errorf("backup: active Vault identity changed since coordinator creation: %w", err),
		)
	}
	if err := visitRetainedAncestorsFromWitness(target.parent, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, c.activeVault.identity.info) {
			return ErrActiveVaultOverlap
		}
		return nil
	}); err != nil {
		return fmt.Errorf("backup: inspect destination ancestors: %w", err)
	}
	finalInfo, statErr := target.parent.root.Lstat(target.finalName)
	if errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	if statErr != nil {
		return fmt.Errorf("backup: inspect destination for Vault overlap: %w", statErr)
	}
	if finalInfo.Mode()&os.ModeSymlink != 0 || !finalInfo.IsDir() {
		return nil
	}
	finalDirectory, err := openExpectedDirectory(target.parent, target.finalName, directoryIdentity{info: finalInfo})
	if err != nil {
		return fmt.Errorf("backup: validate existing destination for Vault overlap: %w", err)
	}
	finalIdentity := finalDirectory.identity.info
	if err := finalDirectory.Close(); err != nil {
		return err
	}
	if os.SameFile(finalIdentity, c.activeVault.identity.info) {
		return ErrActiveVaultOverlap
	}
	if err := visitRetainedAncestors(c.activeVault.path, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, finalIdentity) {
			return ErrActiveVaultOverlap
		}
		return nil
	}); err != nil {
		return fmt.Errorf("backup: inspect active Vault ancestors: %w", err)
	}
	return nil
}

func visitRetainedAncestors(start string, visit func(*retainedDirectory) error) error {
	if visit == nil {
		return errors.New("backup: nil directory ancestor visitor")
	}
	current, err := filepath.Abs(start)
	if err != nil {
		return err
	}
	current = filepath.Clean(current)
	for depth := 0; depth < maxExactTreeDepth; depth++ {
		directory, err := openRetainedDirectory(current)
		if err != nil {
			return err
		}
		visitErr := visit(directory)
		closeErr := directory.Close()
		if err := errors.Join(visitErr, closeErr); err != nil {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
	}
	return errors.New("backup: directory ancestor depth exceeds limit")
}

func visitRetainedAncestorsFromWitness(witness *retainedDirectory, visit func(*retainedDirectory) error) error {
	if witness == nil || witness.root == nil || witness.identity.info == nil || visit == nil {
		return errors.New("backup: invalid retained ancestor witness")
	}
	if err := visit(witness); err != nil {
		return err
	}
	if err := witness.verifyPath(); err != nil {
		return err
	}
	if err := visitRetainedAncestors(filepath.Dir(witness.path), visit); err != nil {
		return err
	}
	return witness.verifyPath()
}

func rejectRestoreDestinationOverlap(source *retainedDirectory, target *destinationTarget) error {
	if source == nil || source.root == nil || source.identity.info == nil ||
		target == nil || target.parent == nil || target.parent.root == nil {
		return errors.New("backup: invalid restore overlap capabilities")
	}
	if err := visitRetainedAncestorsFromWitness(target.parent, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, source.identity.info) {
			return ErrRestoreOverlap
		}
		return nil
	}); err != nil {
		return err
	}
	finalInfo, err := target.parent.root.Lstat(target.finalName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if finalInfo.Mode()&os.ModeSymlink != 0 || !finalInfo.IsDir() {
		return nil
	}
	finalDirectory, err := openExpectedDirectory(target.parent, target.finalName, directoryIdentity{info: finalInfo})
	if err != nil {
		return err
	}
	finalIdentity := finalDirectory.identity.info
	if err := finalDirectory.Close(); err != nil {
		return err
	}
	if os.SameFile(finalIdentity, source.identity.info) {
		return ErrRestoreOverlap
	}
	return visitRetainedAncestors(source.path, func(directory *retainedDirectory) error {
		if os.SameFile(directory.identity.info, finalIdentity) {
			return ErrRestoreOverlap
		}
		return nil
	})
}

func newDestination(raw string) (*destinationTarget, error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, '\x00') || !validPlatformDestinationInput(raw) {
		return nil, errors.New("backup: destination is empty or invalid")
	}
	if err := validatePlatformDestinationNamespace(raw); err != nil {
		return nil, fmt.Errorf("backup: destination namespace: %w", err)
	}
	finalPath, err := filepath.Abs(raw)
	if err != nil {
		return nil, fmt.Errorf("backup: resolve destination: %w", err)
	}
	parent, err := openRetainedDirectory(filepath.Dir(finalPath))
	if err != nil {
		return nil, fmt.Errorf("backup: destination parent: %w", err)
	}
	if err := rejectManagedDestinationAncestor(parent); err != nil {
		_ = parent.Close()
		return nil, err
	}
	if err := parent.acquireSyncHandle(); err != nil {
		_ = parent.Close()
		return nil, fmt.Errorf("backup: destination parent sync capability: %w", err)
	}
	finalName := filepath.Base(finalPath)
	if !validDestinationLeaf(finalName) {
		_ = parent.Close()
		return nil, errors.New("backup: destination leaf is invalid")
	}
	return &destinationTarget{finalPath: finalPath, finalName: finalName, parent: parent}, nil
}

func ensureDestinationAbsent(target *destinationTarget) error {
	if target == nil || target.parent == nil || target.parent.root == nil || !validDestinationLeaf(target.finalName) {
		return errors.New("backup: invalid destination capability")
	}
	if _, err := target.parent.root.Lstat(target.finalName); err == nil {
		return errors.New("backup: destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup: inspect destination: %w", err)
	}
	return target.parent.verifyPath()
}

func existingDirectory(raw string) (string, error) {
	return vault.ValidateExistingDirectory(raw)
}

type retainedDirectoryHooks struct {
	afterNamespaceRetained func() error
}

func openRetainedDirectory(raw string) (*retainedDirectory, error) {
	return openRetainedDirectoryWithHooks(raw, retainedDirectoryHooks{})
}

func openRetainedDirectoryWithHooks(raw string, hooks retainedDirectoryHooks) (*retainedDirectory, error) {
	candidate, err := filepath.Abs(raw)
	if err != nil {
		return nil, err
	}
	if err := validatePlatformDirectoryNamespace(candidate); err != nil {
		return nil, err
	}
	// Retain every namespace component without following reparse points before
	// any ordinary path open. On Windows the component witnesses also omit
	// delete sharing, preventing an ancestor from being replaced while later
	// absolute-path-only APIs are in use.
	path := filepath.Clean(candidate)
	witnesses, witnessInfo, err := retainPlatformDirectoryNamespace(path)
	if err != nil {
		return nil, err
	}
	if hooks.afterNamespaceRetained != nil {
		if err := hooks.afterNamespaceRetained(); err != nil {
			return nil, errors.Join(err, closeNamespaceWitnesses(witnesses))
		}
	}
	validated, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(err, closeNamespaceWitnesses(witnesses))
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errors.Join(err, closeNamespaceWitnesses(witnesses))
	}
	fail := func(cause error) (*retainedDirectory, error) {
		return nil, errors.Join(cause, root.Close(), closeNamespaceWitnesses(witnesses))
	}
	retained, err := root.Stat(".")
	if err != nil {
		return fail(err)
	}
	current, err := os.Lstat(path)
	if err != nil {
		return fail(err)
	}
	if validated.Mode()&os.ModeSymlink != 0 || current.Mode()&os.ModeSymlink != 0 ||
		!validated.IsDir() || !current.IsDir() || !retained.IsDir() ||
		!witnessInfo.IsDir() || !os.SameFile(witnessInfo, retained) ||
		!os.SameFile(validated, retained) || !os.SameFile(current, retained) {
		return fail(errors.New("backup: validated directory identity changed while retaining root"))
	}
	directory := &retainedDirectory{
		path: path, root: root, namespaceWitnesses: witnesses,
		identity: directoryIdentity{info: retained},
	}
	if err := validateRetainedDirectoryCaseSemantics(directory); err != nil {
		return fail(err)
	}
	return directory, nil
}

func closeNamespaceWitnesses(witnesses []*os.File) error {
	var result error
	for index := len(witnesses) - 1; index >= 0; index-- {
		if witnesses[index] != nil {
			result = errors.Join(result, witnesses[index].Close())
		}
	}
	return result
}

func (directory *retainedDirectory) acquireSyncHandle() error {
	if directory == nil || directory.root == nil || directory.identity.info == nil {
		return errors.New("backup: invalid retained directory sync upgrade")
	}
	if directory.syncHandle != nil {
		return nil
	}
	before, err := directory.root.Stat(".")
	if err != nil {
		return err
	}
	beforePath, err := os.Lstat(directory.path)
	if err != nil {
		return err
	}
	if beforePath.Mode()&os.ModeSymlink != 0 || !beforePath.IsDir() ||
		!os.SameFile(before, directory.identity.info) || !os.SameFile(beforePath, before) {
		return errors.New("backup: retained directory changed before sync upgrade")
	}
	if err := validateDirectoryBoundary(before, beforePath); err != nil {
		return err
	}
	handle, err := openDirectorySyncHandle(directory.path)
	if err != nil {
		return err
	}
	fail := func(cause error) error { return errors.Join(cause, handle.Close()) }
	handleInfo, err := handle.Stat()
	if err != nil {
		return fail(err)
	}
	after, afterErr := directory.root.Stat(".")
	afterPath, pathErr := os.Lstat(directory.path)
	if err := errors.Join(afterErr, pathErr); err != nil {
		return fail(err)
	}
	if afterPath.Mode()&os.ModeSymlink != 0 || !handleInfo.IsDir() || !after.IsDir() || !afterPath.IsDir() ||
		!os.SameFile(before, handleInfo) || !os.SameFile(after, handleInfo) ||
		!os.SameFile(afterPath, handleInfo) || !os.SameFile(directory.identity.info, handleInfo) {
		return fail(errors.New("backup: directory identity changed during sync upgrade"))
	}
	if err := errors.Join(
		validateDirectoryBoundary(after, handleInfo),
		validateDirectoryBoundary(after, afterPath),
	); err != nil {
		return fail(err)
	}
	directory.syncHandle = handle
	return nil
}

func (directory *retainedDirectory) Close() error {
	if directory == nil || directory.root == nil {
		return nil
	}
	rootErr := directory.root.Close()
	var syncErr error
	if directory.syncHandle != nil {
		syncErr = directory.syncHandle.Close()
	}
	witnessErr := closeNamespaceWitnesses(directory.namespaceWitnesses)
	err := errors.Join(rootErr, syncErr, witnessErr)
	directory.root = nil
	directory.syncHandle = nil
	directory.namespaceWitnesses = nil
	return err
}

func (directory *retainedDirectory) verifyPath() error {
	if directory == nil || directory.root == nil {
		return errors.New("backup: retained directory is closed")
	}
	retained, err := directory.root.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(directory.path)
	if err != nil {
		return err
	}
	if current.Mode()&os.ModeSymlink != 0 || !current.IsDir() || !retained.IsDir() || !os.SameFile(current, retained) {
		return errors.New("backup: retained directory no longer matches its path")
	}
	return nil
}
