package backup

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestCreateRejectsActiveVaultOverlapBeforeAnyResidueWrite(t *testing.T) {
	fixture := newBackupFixture(t)
	tests := []struct {
		name        string
		destination string
	}{
		{name: "equal", destination: fixture.vaultRoot},
		{name: "inside", destination: filepath.Join(fixture.vaultRoot, "backup")},
		{name: "inside-clean-alias", destination: filepath.Join(fixture.vaultRoot, ".", "nested", "..", "backup")},
		{name: "contains", destination: fixture.root},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := fixture.coordinator.Create(t.Context(), test.destination)
			if !errors.Is(err, ErrActiveVaultOverlap) {
				t.Fatalf("overlap error = %v, want ErrActiveVaultOverlap", err)
			}
		})
	}
	for _, parent := range []string{fixture.root, fixture.vaultRoot} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), stagingPrefix) || strings.HasPrefix(entry.Name(), residueReceiptPrefix) ||
				strings.HasPrefix(entry.Name(), residueTempPrefix) {
				t.Fatalf("overlap check wrote managed residue %q under %s", entry.Name(), parent)
			}
		}
	}

	t.Run("reparse-alias", func(t *testing.T) {
		alias := filepath.Join(fixture.root, "vault-alias")
		if err := os.Symlink(fixture.vaultRoot, alias); err != nil {
			t.Skipf("directory symlink unavailable: %v", err)
		}
		if _, err := fixture.coordinator.Create(t.Context(), filepath.Join(alias, "backup")); err == nil {
			t.Fatal("reparse alias into active Vault was accepted")
		}
	})
}

func TestRestoreRejectsActiveVaultOverlapBeforeOpeningBackupOrWritingResidue(t *testing.T) {
	fixture := newBackupFixture(t)
	missingBackup := filepath.Join(fixture.root, "missing-backup-must-not-be-opened-first")
	tests := []struct {
		name        string
		destination string
	}{
		{name: "equal", destination: fixture.vaultRoot},
		{name: "inside", destination: filepath.Join(fixture.vaultRoot, "restored")},
		{name: "inside-clean-alias", destination: filepath.Join(fixture.vaultRoot, ".", "nested", "..", "restored")},
		{name: "contains", destination: fixture.root},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := fixture.coordinator.Restore(t.Context(), missingBackup, test.destination)
			if !errors.Is(err, ErrActiveVaultOverlap) {
				t.Fatalf("active Restore overlap error = %v, want ErrActiveVaultOverlap", err)
			}
		})
	}
	for _, parent := range []string{fixture.root, fixture.vaultRoot} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), stagingPrefix) || strings.HasPrefix(entry.Name(), restorePrefix) ||
				strings.HasPrefix(entry.Name(), residueReceiptPrefix) || strings.HasPrefix(entry.Name(), residueTempPrefix) {
				t.Fatalf("active Restore overlap wrote managed residue %q under %s", entry.Name(), parent)
			}
		}
	}

	t.Run("8.3 alias when available", func(t *testing.T) {
		longPath, err := windows.UTF16PtrFromString(fixture.vaultRoot)
		if err != nil {
			t.Fatal(err)
		}
		required, err := windows.GetShortPathName(longPath, nil, 0)
		if err != nil || required == 0 {
			t.Logf("BLOCKED: Windows 8.3 active-Vault alias unavailable: %v", err)
			return
		}
		buffer := make([]uint16, required+1)
		if _, err := windows.GetShortPathName(longPath, &buffer[0], uint32(len(buffer))); err != nil {
			t.Logf("BLOCKED: Windows 8.3 active-Vault alias unavailable: %v", err)
			return
		}
		shortPath := windows.UTF16ToString(buffer)
		if filepath.Clean(shortPath) == filepath.Clean(fixture.vaultRoot) {
			t.Log("BLOCKED: Windows 8.3 aliases disabled on this volume")
			return
		}
		if err := fixture.coordinator.Restore(
			t.Context(), missingBackup, filepath.Join(shortPath, "restored"),
		); !errors.Is(err, ErrActiveVaultOverlap) {
			t.Fatalf("8.3 active Restore overlap error = %v", err)
		}
	})
}

func TestCreateParentSwapAfterOverlapNeverWritesReplacementPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("mutating backup publication is qualified only on Windows")
	}
	fixture := newBackupFixture(t)
	parentPath := filepath.Join(fixture.root, "checked-parent")
	if err := os.Mkdir(parentPath, 0o700); err != nil {
		t.Fatal(err)
	}
	movedPath := filepath.Join(fixture.root, "checked-parent-retained")
	canaryPath := filepath.Join(parentPath, "replacement-canary")
	var swapErr error
	_, err := fixture.coordinator.create(
		t.Context(),
		filepath.Join(parentPath, "backup"),
		publicationHooks{
			afterOverlapCheck: func(*destinationTarget) error {
				if swapErr = os.Rename(parentPath, movedPath); swapErr != nil {
					return swapErr
				}
				if err := os.Mkdir(parentPath, 0o700); err != nil {
					return err
				}
				return os.WriteFile(canaryPath, []byte("unchecked replacement"), 0o600)
			},
		},
	)
	if err == nil {
		t.Fatal("parent path replacement unexpectedly allowed publication")
	}
	if swapErr != nil {
		entries, readErr := os.ReadDir(parentPath)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("OS-blocked parent swap still received writes: %+v, %v", entries, readErr)
		}
		return
	}
	data, readErr := os.ReadFile(canaryPath)
	if readErr != nil || string(data) != "unchecked replacement" {
		t.Fatalf("replacement parent canary changed: %q, %v; create error: %v", data, readErr, err)
	}
	entries, readErr := os.ReadDir(parentPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(canaryPath) {
		t.Fatalf("unchecked replacement parent received backup writes: %+v", entries)
	}
}

func TestRestoreRejectsBackupSourceOverlapBeforeAnyResidueWrite(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "restore-overlap", "restore overlap identity witness")
	backupParent := t.TempDir()
	backupPath := filepath.Join(backupParent, "restore-overlap-source")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		destination string
	}{
		{name: "equal", destination: backupPath},
		{name: "inside", destination: filepath.Join(backupPath, "nested-vault")},
		{name: "inside-clean-alias", destination: filepath.Join(backupPath, ".", "nested", "..", "nested-vault")},
		{name: "contains", destination: backupParent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := fixture.coordinator.Restore(t.Context(), backupPath, test.destination); !errors.Is(err, ErrRestoreOverlap) {
				t.Fatalf("restore overlap error = %v, want ErrRestoreOverlap", err)
			}
			if err := verifyBackupTree(t.Context(), backupPath, manifest); err != nil {
				t.Fatalf("overlap rejection changed backup source: %v", err)
			}
		})
	}
	for _, parent := range []string{backupParent, backupPath} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), stagingPrefix) || strings.HasPrefix(entry.Name(), restorePrefix) ||
				strings.HasPrefix(entry.Name(), residueReceiptPrefix) ||
				strings.HasPrefix(entry.Name(), residueTempPrefix) {
				t.Fatalf("restore overlap check wrote managed residue %q under %s", entry.Name(), parent)
			}
		}
	}
}

func TestRestoreRejectsWindowsShortPathAliasIntoBackupWhenAvailable(t *testing.T) {
	fixture := newBackupFixture(t)
	backupPath := filepath.Join(fixture.root, "restore-short-path-source")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	longPath, err := windows.UTF16PtrFromString(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	required, err := windows.GetShortPathName(longPath, nil, 0)
	if err != nil || required == 0 {
		t.Logf("BLOCKED: Windows 8.3 short-path qualification is unavailable: %v", err)
		return
	}
	buffer := make([]uint16, required+1)
	if _, err := windows.GetShortPathName(longPath, &buffer[0], uint32(len(buffer))); err != nil {
		t.Logf("BLOCKED: Windows 8.3 short-path qualification is unavailable: %v", err)
		return
	}
	shortPath := windows.UTF16ToString(buffer)
	if filepath.Clean(shortPath) == filepath.Clean(backupPath) {
		t.Log("BLOCKED: Windows 8.3 short-path alias is disabled on this volume")
		return
	}
	if err := fixture.coordinator.Restore(t.Context(), backupPath, filepath.Join(shortPath, "aliased-vault")); !errors.Is(err, ErrRestoreOverlap) {
		t.Fatalf("8.3 restore overlap error = %v, want ErrRestoreOverlap", err)
	}
	if err := verifyBackupTree(t.Context(), backupPath, manifest); err != nil {
		t.Fatalf("8.3 overlap rejection changed backup source: %v", err)
	}
}
