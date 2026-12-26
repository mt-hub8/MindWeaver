package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func TestExactTreeWalkerBatchesWideDirectoryAndHonorsCancellation(t *testing.T) {
	rootPath := t.TempDir()
	const fileCount = directoryReadBatch*3 + 7
	for index := 0; index < fileCount; index++ {
		name := fmt.Sprintf("entry-%04d", index)
		if err := os.WriteFile(filepath.Join(rootPath, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := openRetainedDirectory(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	expectedFiles := func() map[string]bool {
		files := make(map[string]bool, fileCount)
		for index := 0; index < fileCount; index++ {
			files[fmt.Sprintf("entry-%04d", index)] = false
		}
		return files
	}
	if err := verifyExpectedTreeRoot(t.Context(), root, expectedFiles(), map[string]struct{}{".": {}}, "wide test tree"); err != nil {
		t.Fatalf("wide exact-tree verification: %v", err)
	}
	canceling := newCancelAfterChecksContext(t.Context(), 40)
	err = verifyExpectedTreeRoot(canceling, root, expectedFiles(), map[string]struct{}{".": {}}, "wide canceled tree")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("wide exact-tree cancellation error = %v", err)
	}
}

func TestTreeDirectorySyncIsBoundedCancelableAndPostOrder(t *testing.T) {
	t.Run("wide and cancelable", func(t *testing.T) {
		rootPath := t.TempDir()
		const fileCount = directoryReadBatch*3 + 7
		files := func() map[string]bool {
			expected := make(map[string]bool, fileCount)
			for index := 0; index < fileCount; index++ {
				name := fmt.Sprintf("entry-%04d", index)
				expected[name] = false
			}
			return expected
		}
		for name := range files() {
			if err := os.WriteFile(filepath.Join(rootPath, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		root, err := openRetainedDirectory(rootPath)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := syncExpectedTreeDirectoriesRoot(t.Context(), root, files(), map[string]struct{}{".": {}}, "wide sync tree"); err != nil {
			t.Fatalf("wide bounded sync: %v", err)
		}
		canceling := newCancelAfterChecksContext(t.Context(), 40)
		err = syncExpectedTreeDirectoriesRoot(canceling, root, files(), map[string]struct{}{".": {}}, "canceled sync tree")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("tree sync cancellation error = %v", err)
		}
	})

	t.Run("absolute entry bound", func(t *testing.T) {
		root, err := openRetainedDirectory(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		files := make(map[string]bool, maxExactTreeEntries)
		for index := 0; index < maxExactTreeEntries; index++ {
			files[fmt.Sprintf("expected-%06d", index)] = false
		}
		err = syncExpectedTreeDirectoriesRoot(t.Context(), root, files, map[string]struct{}{".": {}}, "oversized sync tree")
		if err == nil || !strings.Contains(err.Error(), "entry count") {
			t.Fatalf("oversized sync error = %v", err)
		}
	})

	t.Run("post order", func(t *testing.T) {
		rootPath := t.TempDir()
		if err := os.MkdirAll(filepath.Join(rootPath, "child", "grandchild"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootPath, "child", "grandchild", "file"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := openRetainedDirectory(rootPath)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		visited := make([]string, 0, 3)
		err = walkExpectedTreeRoot(
			t.Context(), root,
			map[string]bool{"child/grandchild/file": false},
			map[string]struct{}{".": {}, "child": {}, "child/grandchild": {}},
			"post-order tree",
			func(_ context.Context, _ *retainedDirectory, relative string, _ os.FileInfo) error {
				visited = append(visited, relative)
				return nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"child/grandchild", "child", "."}
		if len(visited) != len(want) {
			t.Fatalf("post-order visits = %#v", visited)
		}
		for index := range want {
			if visited[index] != want[index] {
				t.Fatalf("post-order visits = %#v, want %#v", visited, want)
			}
		}
	})
}

func TestBackupVerificationRejectsEveryUnlistedArtifactAndSidecarFailure(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "exact-tree", "exact backup tree content")
	destination := filepath.Join(t.TempDir(), "backup")
	manifest, err := fixture.coordinator.Create(t.Context(), destination)
	if err != nil {
		t.Fatal(err)
	}

	extra := filepath.Join(destination, "data", store.DatabaseFileName+"-wal")
	if err := os.WriteFile(extra, []byte("unlisted user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupTree(t.Context(), destination, manifest); err == nil || !strings.Contains(err.Error(), "unlisted artifact") {
		t.Fatalf("verify extra artifact error = %v", err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(destination, manifestFileName)); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupTree(t.Context(), destination, manifest); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("verify missing manifest error = %v", err)
	}

	blocked := filepath.Join(t.TempDir(), "snapshot")
	if err := os.Mkdir(blocked+"-wal", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked+"-wal", "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeSQLiteSidecars(blocked); err == nil {
		t.Fatal("sidecar removal failure was ignored")
	}
}

func TestRetainedBackupRootDoesNotFollowReplacedAncestor(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "retained-root", "retained root source must win over replacement canary")
	backupPath := filepath.Join(fixture.root, "backup-retained-root")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openRetainedDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := verifyBackupTreeRoot(t.Context(), root, manifest); err != nil {
		t.Fatal(err)
	}

	moved := backupPath + "-moved"
	canary := []byte("ROOT-OUTSIDE-CANARY-MUST-NOT-BE-READ")
	renameErr := os.Rename(backupPath, moved)
	if renameErr == nil {
		if err := os.MkdirAll(filepath.Join(backupPath, filepath.Dir(filepath.FromSlash(manifest.Database.Path))), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backupPath, filepath.FromSlash(manifest.Database.Path)), canary, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		// Windows os.Root retains a non-delete-sharing directory handle. The
		// ordinary rename attack still runs and is safe when the kernel blocks it.
		t.Logf("ancestor rename blocked by retained root: %v", renameErr)
	}

	destination := filepath.Join(fixture.root, "copied-snapshot.sqlite3")
	if err := copyVerifiedArtifact(t.Context(), root, manifest.Database, destination); err != nil {
		t.Fatalf("copy through retained root: %v", err)
	}
	copied, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(copied) == string(canary) || int64(len(copied)) != manifest.Database.Size {
		t.Fatal("artifact copy escaped to the replacement ancestor")
	}
}

func TestRetainedBackupRootRejectsArtifactSymlinkAfterVerification(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "artifact-symlink", "artifact symlink canary isolation")
	backupPath := filepath.Join(fixture.root, "backup-artifact-symlink")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openRetainedDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := verifyBackupTreeRoot(t.Context(), root, manifest); err != nil {
		t.Fatal(err)
	}

	artifact := manifest.Blobs[0]
	artifactPath := filepath.Join(backupPath, filepath.FromSlash(artifact.Path))
	if err := os.Rename(artifactPath, artifactPath+".original"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(fixture.root, "outside-canary")
	canary := []byte("ARTIFACT-OUTSIDE-CANARY-MUST-NOT-BE-READ")
	if err := os.WriteFile(outside, canary, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, artifactPath); err != nil {
		if runtime.GOOS == "windows" || errors.Is(err, os.ErrPermission) {
			t.Skipf("artifact symlink permission unavailable: %v", err)
		}
		t.Fatal(err)
	}

	destination := filepath.Join(fixture.root, "must-not-copy-canary")
	if err := copyVerifiedArtifact(t.Context(), root, artifact, destination); err == nil {
		t.Fatal("symlinked artifact was accepted after verification")
	}
	if data, err := os.ReadFile(destination); err == nil && string(data) == string(canary) {
		t.Fatal("outside canary was copied through artifact symlink")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestRetainedBackupRootRejectsArtifactDirectoryAfterVerification(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "artifact-directory", "artifact directory replacement isolation")
	backupPath := filepath.Join(fixture.root, "backup-artifact-directory")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openRetainedDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := verifyBackupTreeRoot(t.Context(), root, manifest); err != nil {
		t.Fatal(err)
	}

	artifact := manifest.Blobs[0]
	artifactPath := filepath.Join(backupPath, filepath.FromSlash(artifact.Path))
	if err := os.Rename(artifactPath, artifactPath+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(artifactPath, 0o700); err != nil {
		t.Fatal(err)
	}
	canary := filepath.Join(artifactPath, "canary")
	if err := os.WriteFile(canary, []byte("directory replacement canary"), 0o600); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(fixture.root, "must-not-copy-directory")
	if err := copyVerifiedArtifact(t.Context(), root, artifact, destination); err == nil {
		t.Fatal("directory artifact was accepted after verification")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory replacement created a destination artifact: %v", err)
	}
	if data, err := os.ReadFile(canary); err != nil || string(data) != "directory replacement canary" {
		t.Fatalf("directory replacement canary changed: %q, %v", data, err)
	}
}

func TestInspectRootFileHonorsCanceledContext(t *testing.T) {
	rootPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootPath, "artifact"), []byte("must not be hashed after cancellation"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := openRetainedDirectory(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := inspectRootFile(ctx, root, "artifact", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("inspect error = %v, want context cancellation", err)
	}
}
