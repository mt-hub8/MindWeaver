//go:build !windows

package knowledge_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func secureBLOB001SandboxPath(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return errors.New("BLOB001_SANDBOX_SECURITY_UNAVAILABLE")
	}
	mode := os.FileMode(0o600)
	if info.IsDir() {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}

func verifyBLOB001SandboxHandle(file *os.File, directory bool) error {
	if file == nil {
		return errors.New("BLOB001_SANDBOX_HANDLE_INVALID")
	}
	info, err := file.Stat()
	if err != nil || info.IsDir() != directory || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("BLOB001_SANDBOX_HANDLE_INVALID")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errors.New("BLOB001_SANDBOX_OWNER_INVALID")
	}
	return nil
}

// The Windows fixed-volume check has no Unix equivalent. Require the
// test-only child directory to be a real, private directory below the
// system temporary root, in addition to the existing nonce and UID checks.
func validateBLOB001SandboxDirectory(dir *os.File) error {
	name := filepath.Clean(dir.Name())
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil || name != resolved {
		return errors.New("BLOB001_SANDBOX_PATH_INVALID")
	}
	root, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return errors.New("BLOB001_SANDBOX_OUTSIDE_TEMP")
	}
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(name)
	if err != nil || !current.IsDir() || !os.SameFile(current, info) {
		return errors.New("BLOB001_SANDBOX_IDENTITY_CHANGED")
	}
	return nil
}
