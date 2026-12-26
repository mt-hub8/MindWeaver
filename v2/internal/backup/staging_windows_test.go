package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestStagingCleanupStaysAnchoredWhenParentPathIsReplaced(t *testing.T) {
	base := t.TempDir()
	parentPath := filepath.Join(base, "destination-parent")
	if err := os.Mkdir(parentPath, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, err := openRetainedDirectory(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	staging, err := createStagingDirectory(parent, stagingPrefix, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if err := staging.directory.root.WriteFile("owned", []byte("owned staging"), 0o600); err != nil {
		t.Fatal(err)
	}

	movedParent := parentPath + "-moved"
	externalTree := filepath.Join(base, "external-tree")
	if err := os.MkdirAll(externalTree, 0o700); err != nil {
		t.Fatal(err)
	}
	canaryPath := filepath.Join(externalTree, "external-canary")
	if err := os.WriteFile(canaryPath, []byte("outside tree"), 0o600); err != nil {
		t.Fatal(err)
	}

	renameErr := os.Rename(parentPath, movedParent)
	if renameErr == nil {
		replacementStaging := filepath.Join(parentPath, staging.name)
		if err := os.MkdirAll(replacementStaging, 0o700); err != nil {
			t.Fatal(err)
		}
		canaryPath = filepath.Join(replacementStaging, "external-canary")
		if err := os.WriteFile(canaryPath, []byte("outside tree"), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Logf("parent rename blocked by retained root: %v", renameErr)
	}
	cleanupErr := cleanupStagingTree(staging, parent, "attack-test")
	if data, err := os.ReadFile(canaryPath); err != nil || string(data) != "outside tree" {
		t.Fatalf("replacement tree was deleted or changed: %q, %v", data, err)
	}
	retainedParentPath := parentPath
	if renameErr == nil {
		retainedParentPath = movedParent
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if cleanupErr != nil {
			t.Fatalf("retained-parent cleanup error = %v", cleanupErr)
		}
		if _, err := os.Lstat(filepath.Join(retainedParentPath, staging.name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owned staging remains after bounded cleanup: %v", err)
		}
		return
	}
	if !errors.Is(cleanupErr, ErrCleanupResidual) {
		t.Fatalf("cleanup error = %v, want retained staging residue", cleanupErr)
	}
	if data, err := os.ReadFile(filepath.Join(retainedParentPath, staging.name, "owned")); err != nil || string(data) != "owned staging" {
		t.Fatalf("retained staging tree changed: %q, %v", data, err)
	}
}

func TestWindowsBoundedCleanupRemovesOwnedTreeAndFailedCreateResidue(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Tier-1 identity-bound cleanup is Windows-only")
	}
	t.Run("wide nested staging", func(t *testing.T) {
		parentPath := t.TempDir()
		parent, err := openRetainedDirectory(parentPath)
		if err != nil {
			t.Fatal(err)
		}
		defer parent.Close()
		staging, err := createStagingDirectory(parent, stagingPrefix, "destination")
		if err != nil {
			t.Fatal(err)
		}
		if err := staging.directory.root.MkdirAll("nested/child", 0o700); err != nil {
			t.Fatal(err)
		}
		for index := 0; index < directoryReadBatch*3+7; index++ {
			name := filepath.Join("nested", "child", fmt.Sprintf("entry-%04d", index))
			if err := staging.directory.root.WriteFile(name, []byte("owned"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for index := 0; index < directoryReadBatch+7; index++ {
			directory := filepath.Join("nested", fmt.Sprintf("sibling-%04d", index))
			if err := staging.directory.root.Mkdir(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := staging.directory.root.WriteFile(filepath.Join(directory, "owned"), []byte("owned"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		stagingPath := staging.directory.path
		if err := cleanupStagingTree(staging, parent, "bounded-test"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(stagingPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owned staging remains: %v", err)
		}
	})

	t.Run("ordinary failed create", func(t *testing.T) {
		fixture := newBackupFixture(t)
		fixture.addDocument(t, "failed-create-cleanup", "ordinary failure must not consume staging disk")
		injected := errors.New("injected pre-rename failure")
		_, err := fixture.coordinator.create(t.Context(), filepath.Join(fixture.root, "must-not-publish"), publicationHooks{
			afterStagingCloseBeforeRename: func(string) error { return injected },
		})
		if !errors.Is(err, injected) || !errors.Is(err, ErrCleanupResidual) {
			t.Fatalf("failed Create error = %v, want injected and CleanupResidual", err)
		}
		page, err := ListResidues(t.Context(), fixture.root, 10)
		if err != nil || len(page.Items) != 1 || page.Items[0].State != ResidueStateStaging {
			t.Fatalf("ordinary failed Create residue = %+v, %v, want staging", page, err)
		}
		if err := fixture.coordinator.RecoverResidue(t.Context(), fixture.root, page.Items[0]); err != nil {
			t.Fatalf("recover ordinary failed Create: %v", err)
		}
	})
}

func TestRenameConsumedErrorsNeverRunOldStagingCleanup(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "consumed-publication", "rename success must dominate later errors")

	t.Run("Create", func(t *testing.T) {
		destination := filepath.Join(fixture.root, "consumed-create")
		var oldStaging string
		syncFailure := errors.New("injected post-rename Create sync failure")
		_, err := fixture.coordinator.create(t.Context(), destination, publicationHooks{
			afterStagingCloseBeforeRename: func(path string) error {
				oldStaging = path
				return nil
			},
			syncParent: func(*retainedDirectory) error {
				if err := os.Mkdir(oldStaging, 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(oldStaging, "replacement-canary"), []byte("replacement"), 0o600); err != nil {
					return err
				}
				return syncFailure
			},
		})
		if !errors.Is(err, ErrPublicationUncertain) || !errors.Is(err, syncFailure) || errors.Is(err, ErrCleanupResidual) {
			t.Fatalf("Create error classification = %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(oldStaging, "replacement-canary")); err != nil || string(data) != "replacement" {
			t.Fatalf("Create old-name replacement changed: %q, %v", data, err)
		}
	})

	t.Run("Restore", func(t *testing.T) {
		backupPath := filepath.Join(fixture.root, "restore-source-for-consumed-error")
		if _, err := fixture.coordinator.Create(t.Context(), backupPath); err != nil {
			t.Fatal(err)
		}
		destination := filepath.Join(fixture.root, "consumed-restore")
		var oldStaging string
		syncFailure := errors.New("injected post-rename Restore sync failure")
		err := fixture.coordinator.restore(t.Context(), backupPath, destination, publicationHooks{
			afterStagingCloseBeforeRename: func(path string) error {
				oldStaging = path
				return nil
			},
			syncParent: func(*retainedDirectory) error {
				if err := os.Mkdir(oldStaging, 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(oldStaging, "replacement-canary"), []byte("replacement"), 0o600); err != nil {
					return err
				}
				return syncFailure
			},
		})
		if !errors.Is(err, ErrPublicationUncertain) || !errors.Is(err, syncFailure) || errors.Is(err, ErrCleanupResidual) {
			t.Fatalf("Restore error classification = %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(oldStaging, "replacement-canary")); err != nil || string(data) != "replacement" {
			t.Fatalf("Restore old-name replacement changed: %q, %v", data, err)
		}
	})
}
