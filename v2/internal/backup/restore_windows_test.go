package backup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func TestCreateRejectsStructurallyValidCanonicalRAGCorruption(t *testing.T) {
	fixture := newBackupFixture(t)
	seedBackupAsk(t, fixture.database, "create-corrupt")
	mutateBackupSQLite(t, filepath.Join(fixture.vaultRoot, "live.db"), false, `
		UPDATE conversations SET revision = revision + 1 WHERE id = 'create-corrupt'
	`)
	if err := fixture.database.IntegrityCheck(t.Context()); err != nil {
		t.Fatalf("corrupt fixture must remain SQLite/FK/FTS valid: %v", err)
	}
	if err := fixture.database.CanonicalConsistencyCheck(t.Context()); !errors.Is(err, store.ErrCanonicalConsistency) {
		t.Fatalf("fixture canonical error = %v, want ErrCanonicalConsistency", err)
	}
	destination := filepath.Join(fixture.root, "must-not-back-up-semantic-corruption")
	if _, err := fixture.coordinator.Create(t.Context(), destination); !errors.Is(err, store.ErrCanonicalConsistency) {
		t.Fatalf("Create canonical corruption error = %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canonical-corrupt backup destination exists: %v", err)
	}
}

func TestCreateNeverCommitsDatabaseChangedAfterQualification(t *testing.T) {
	fixture := newBackupFixture(t)
	seedBackupAsk(t, fixture.database, "create-gap-corrupt")
	destination := filepath.Join(fixture.root, "must-not-commit-post-qualification-corruption")
	_, err := fixture.coordinator.create(t.Context(), destination, publicationHooks{
		afterCreateQualificationBeforeCommitment: func(databasePath string) error {
			mutateBackupSQLite(t, databasePath, true, `
				UPDATE conversations SET revision = revision + 1 WHERE id = 'create-gap-corrupt'
			`)
			assertStructurallyValidCanonicalCorruption(t, databasePath)
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "database bytes changed across semantic qualification") ||
		!errors.Is(err, ErrCleanupResidual) {
		t.Fatalf("Create post-qualification mutation error = %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-qualification-corrupt backup destination exists: %v", err)
	}
	page, err := ListResidues(t.Context(), fixture.root, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].State != ResidueStateStaging {
		t.Fatalf("Create post-qualification residue = %+v, %v, want staging", page, err)
	}
	if err := fixture.coordinator.RecoverResidue(t.Context(), fixture.root, page.Items[0]); err != nil {
		t.Fatalf("recover Create post-qualification residue: %v", err)
	}
}

func TestRestoreRawQualificationRejectsLateCanonicalRAGCorruption(t *testing.T) {
	fixture := newBackupFixture(t)
	seedBackupAsk(t, fixture.database, "restore-corrupt")
	backupPath := filepath.Join(fixture.root, "semantic-source-backup")
	if _, err := fixture.coordinator.Create(t.Context(), backupPath); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(fixture.root, "must-not-restore-semantic-corruption")
	err := fixture.coordinator.restore(t.Context(), backupPath, destination, publicationHooks{
		beforeRestoreQualification: func(databasePath string) error {
			mutateBackupSQLite(t, databasePath, true, `
				UPDATE conversations SET revision = revision + 1 WHERE id = 'restore-corrupt'
			`)
			return nil
		},
	})
	if !errors.Is(err, store.ErrCanonicalConsistency) {
		t.Fatalf("Restore late canonical corruption error = %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canonical-corrupt restore destination exists: %v", err)
	}
}

func TestRestoreNeverCommitsDatabaseChangedAfterQualification(t *testing.T) {
	fixture := newBackupFixture(t)
	seedBackupAsk(t, fixture.database, "restore-gap-corrupt")
	backupPath := filepath.Join(fixture.root, "post-qualification-source-backup")
	if _, err := fixture.coordinator.Create(t.Context(), backupPath); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(fixture.root, "must-not-publish-post-qualification-corruption")
	err := fixture.coordinator.restore(t.Context(), backupPath, destination, publicationHooks{
		afterRestoreQualificationBeforeCommitment: func(databasePath string) error {
			mutateBackupSQLite(t, databasePath, true, `
				UPDATE conversations SET revision = revision + 1 WHERE id = 'restore-gap-corrupt'
			`)
			assertStructurallyValidCanonicalCorruption(t, databasePath)
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "database bytes changed across semantic qualification") ||
		!errors.Is(err, ErrCleanupResidual) {
		t.Fatalf("Restore post-qualification mutation error = %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-qualification-corrupt restore destination exists: %v", err)
	}
	page, err := ListResidues(t.Context(), fixture.root, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].State != ResidueStateStaging {
		t.Fatalf("Restore post-qualification residue = %+v, %v, want staging", page, err)
	}
	if err := fixture.coordinator.RecoverResidue(t.Context(), fixture.root, page.Items[0]); err != nil {
		t.Fatalf("recover Restore post-qualification residue: %v", err)
	}
}

func TestRestoreEmptyBackupPreservesExactVaultShape(t *testing.T) {
	fixture := newBackupFixture(t)
	backupPath := filepath.Join(fixture.root, "empty-backup")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Blobs) != 0 {
		t.Fatalf("empty backup has %d blobs", len(manifest.Blobs))
	}
	destination := filepath.Join(fixture.root, "empty-restored-vault")
	if err := fixture.coordinator.Restore(t.Context(), backupPath, destination); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRejectsCorruptionTraversalFutureAndExistingTarget(t *testing.T) {
	t.Run("database corruption", func(t *testing.T) {
		fixture := newBackupFixture(t)
		fixture.addDocument(t, "database-tamper", "database tamper searchable text")
		backupPath := filepath.Join(fixture.root, "backup")
		manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
		if err != nil {
			t.Fatal(err)
		}
		path, err := resolveArtifactPath(backupPath, manifest.Database.Path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteAt([]byte("CORRUPT"), 128); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if err := fixture.coordinator.Restore(t.Context(), backupPath, filepath.Join(fixture.root, "restored")); err == nil {
			t.Fatal("corrupt database restore unexpectedly succeeded")
		}
	})

	t.Run("blob corruption", func(t *testing.T) {
		fixture := newBackupFixture(t)
		fixture.addDocument(t, "tamper", "tamper detection searchable text")
		backupPath := filepath.Join(fixture.root, "backup")
		manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
		if err != nil {
			t.Fatal(err)
		}
		path, err := resolveArtifactPath(backupPath, manifest.Blobs[0].Path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}
		destination := filepath.Join(fixture.root, "must-not-exist")
		if err := fixture.coordinator.Restore(t.Context(), backupPath, destination); err == nil {
			t.Fatal("corrupt blob restore unexpectedly succeeded")
		}
		if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed restore published destination: %v", err)
		}
	})

	for _, test := range []struct {
		name   string
		mutate func(t *testing.T, path string, manifest Manifest)
	}{
		{
			name: "path traversal",
			mutate: func(t *testing.T, path string, manifest Manifest) {
				manifest.Blobs[0].Path = "../outside"
				rewriteManifest(t, path, manifest)
			},
		},
		{
			name: "future schema",
			mutate: func(t *testing.T, path string, manifest Manifest) {
				manifest.SchemaVersion = 1_000_000
				rewriteManifest(t, path, manifest)
			},
		},
		{
			name: "schema label mismatch",
			mutate: func(t *testing.T, path string, manifest Manifest) {
				manifest.SchemaVersion = 1
				rewriteManifest(t, path, manifest)
			},
		},
		{
			name: "unknown field",
			mutate: func(t *testing.T, path string, manifest Manifest) {
				data, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				data = append(data[:len(data)-1], []byte(`,"unexpected":true}`)...)
				if err := os.WriteFile(filepath.Join(path, manifestFileName), data, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "duplicate field",
			mutate: func(t *testing.T, path string, manifest Manifest) {
				data, err := os.ReadFile(filepath.Join(path, manifestFileName))
				if err != nil {
					t.Fatal(err)
				}
				data = []byte(strings.Replace(string(data), "{", `{"format_version":1,`, 1))
				if err := os.WriteFile(filepath.Join(path, manifestFileName), data, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newBackupFixture(t)
			fixture.addDocument(t, "manifest", "manifest validation searchable text")
			backupPath := filepath.Join(fixture.root, "backup")
			manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(t, backupPath, manifest)
			if err := fixture.coordinator.Restore(t.Context(), backupPath, filepath.Join(fixture.root, "restored")); err == nil {
				t.Fatalf("%s restore unexpectedly succeeded", test.name)
			}
		})
	}

	t.Run("existing destination", func(t *testing.T) {
		fixture := newBackupFixture(t)
		fixture.addDocument(t, "existing", "existing target searchable text")
		backupPath := filepath.Join(fixture.root, "backup")
		if _, err := fixture.coordinator.Create(t.Context(), backupPath); err != nil {
			t.Fatal(err)
		}
		destination := filepath.Join(fixture.root, "existing-target")
		if err := os.Mkdir(destination, 0o700); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(destination, "marker")
		if err := os.WriteFile(marker, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fixture.coordinator.Restore(t.Context(), backupPath, destination); err == nil {
			t.Fatal("restore over existing target unexpectedly succeeded")
		}
		data, err := os.ReadFile(marker)
		if err != nil || string(data) != "untouched" {
			t.Fatalf("existing target changed: %q, %v", data, err)
		}
	})
}

func TestCreateRejectsFileOverwriteAfterStagedVerification(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "publish-overwrite", "create publication content commitment")
	destination := filepath.Join(fixture.root, "tampered-backup")
	outsideCanary := filepath.Join(fixture.root, "create-outside-canary")
	if err := os.WriteFile(outsideCanary, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := fixture.coordinator.create(t.Context(), destination, publicationHooks{
		afterStagingCloseBeforeRename: func(stagingPath string) error {
			return os.WriteFile(
				filepath.Join(stagingPath, filepath.FromSlash(databasePath)),
				[]byte("tampered database"),
				0o600,
			)
		},
	})
	if !errors.Is(err, ErrPublicationUncertain) {
		t.Fatalf("Create descendant overwrite error = %v, want ErrPublicationUncertain", err)
	}
	if data, err := os.ReadFile(filepath.Join(destination, filepath.FromSlash(databasePath))); err != nil || string(data) != "tampered database" {
		t.Fatalf("uncertain backup target was deleted or changed: %q, %v", data, err)
	}
	if data, err := os.ReadFile(outsideCanary); err != nil || string(data) != "outside" {
		t.Fatalf("outside canary was deleted or changed: %q, %v", data, err)
	}
}

func TestRestoreRejectsExtraNodeAfterStagedVerification(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "restore-extra", "restore publication tree commitment")
	backupPath := filepath.Join(fixture.root, "source-backup")
	if _, err := fixture.coordinator.Create(t.Context(), backupPath); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(fixture.root, "tampered-restore")
	outsideCanary := filepath.Join(fixture.root, "restore-outside-canary")
	if err := os.WriteFile(outsideCanary, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := fixture.coordinator.restore(t.Context(), backupPath, destination, publicationHooks{
		afterStagingCloseBeforeRename: func(stagingPath string) error {
			return os.WriteFile(filepath.Join(stagingPath, "unexpected-extra"), []byte("extra"), 0o600)
		},
	})
	if !errors.Is(err, ErrPublicationUncertain) {
		t.Fatalf("Restore extra-node error = %v, want ErrPublicationUncertain", err)
	}
	if data, err := os.ReadFile(filepath.Join(destination, "unexpected-extra")); err != nil || string(data) != "extra" {
		t.Fatalf("uncertain restored target was deleted or changed: %q, %v", data, err)
	}
	if data, err := os.ReadFile(outsideCanary); err != nil || string(data) != "outside" {
		t.Fatalf("outside canary was deleted or changed: %q, %v", data, err)
	}
}

func TestRestoreRejectsDifferentQualifiedDatabaseAfterCommitment(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "restore-db-replacement", "database commitment must include all user rows")
	backupPath := filepath.Join(fixture.root, "source-backup")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(fixture.root, "different-valid-database")
	outsideCanary := filepath.Join(fixture.root, "database-replacement-canary")
	if err := os.WriteFile(outsideCanary, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	err = fixture.coordinator.restore(t.Context(), backupPath, destination, publicationHooks{
		afterStagingCloseBeforeRename: func(stagingPath string) error {
			databaseFile := filepath.Join(stagingPath, filepath.FromSlash(databasePath))
			database, err := store.Open(t.Context(), databaseFile, store.Options{})
			if err != nil {
				return err
			}
			_, configErr := database.SaveOllamaConfig(t.Context(), store.SaveOllamaConfigParams{
				ExpectedVersion: 0,
				Endpoint:        "http://127.0.0.1:11434",
				Model:           "replacement-model",
				Timeout:         5 * time.Second,
			})
			_, conversationErr := database.CreateConversation(t.Context(), "replacement-conversation", "Replacement")
			closeErr := database.Close()
			sidecarErr := removeSQLiteSidecars(databaseFile)
			return errors.Join(configErr, conversationErr, closeErr, sidecarErr)
		},
	})
	if !errors.Is(err, ErrPublicationUncertain) {
		t.Fatalf("different valid database error = %v, want ErrPublicationUncertain", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Lstat(filepath.Join(destination, filepath.FromSlash(databasePath)) + suffix); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("published verification left SQLite sidecar %s: %v", suffix, statErr)
		}
	}
	version, err := store.InspectSchemaVersion(t.Context(), filepath.Join(destination, filepath.FromSlash(databasePath)))
	if err != nil {
		t.Fatal(err)
	}
	supported, err := store.SupportedSchemaVersion()
	if err != nil || version != supported {
		t.Fatalf("replacement database schema = %d, supported=%d, err=%v", version, supported, err)
	}
	replacement, err := store.Open(t.Context(), filepath.Join(destination, filepath.FromSlash(databasePath)), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	config, configErr := replacement.GetActiveOllamaConfig(t.Context())
	conversation, conversationErr := replacement.GetConversation(t.Context(), "replacement-conversation")
	references, referencesErr := replacement.ReferencedBlobIDs(t.Context(), maxBackupArtifacts-1)
	closeErr := replacement.Close()
	if err := errors.Join(configErr, conversationErr, referencesErr, closeErr); err != nil {
		t.Fatalf("replacement database is not otherwise valid: %v", err)
	}
	if config.Model != "replacement-model" || conversation.Title != "Replacement" {
		t.Fatalf("replacement rows missing: config=%#v conversation=%#v", config, conversation)
	}
	if len(references) != len(manifest.Blobs) {
		t.Fatalf("replacement blob references = %d, want %d", len(references), len(manifest.Blobs))
	}
	for index := range references {
		if references[index] != manifest.Blobs[index].BlobID {
			t.Fatalf("replacement blob reference %d = %q, want %q", index, references[index], manifest.Blobs[index].BlobID)
		}
	}
	if data, err := os.ReadFile(outsideCanary); err != nil || string(data) != "outside" {
		t.Fatalf("outside canary was deleted or changed: %q, %v", data, err)
	}
}

func TestPublishedRestoreVerificationIsByteOnlyAndLeavesNoSQLiteSidecars(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "byte-only-verification", "published restore verification must be non-mutating")
	backupPath := filepath.Join(fixture.root, "source-backup")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(fixture.root, "restored")
	if err := fixture.coordinator.Restore(t.Context(), backupPath, destination); err != nil {
		t.Fatal(err)
	}
	root, err := openRetainedDirectory(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	databaseBefore, err := inspectRootFile(t.Context(), root, databasePath, "")
	if err != nil {
		t.Fatal(err)
	}
	infoBefore, err := root.root.Stat(filepath.FromSlash(databasePath))
	if err != nil {
		t.Fatal(err)
	}
	schemaVersion, err := store.SupportedSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	commitment := restoredVaultCommitment{
		schemaVersion: schemaVersion,
		database:      databaseBefore,
		blobs:         cloneArtifacts(manifest.Blobs),
	}
	if err := verifyRestoredVaultRoot(t.Context(), root, commitment); err != nil {
		t.Fatal(err)
	}
	databaseAfter, err := inspectRootFile(t.Context(), root, databasePath, "")
	if err != nil {
		t.Fatal(err)
	}
	infoAfter, err := root.root.Stat(filepath.FromSlash(databasePath))
	if err != nil {
		t.Fatal(err)
	}
	if databaseAfter != databaseBefore || !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Fatalf("published verifier mutated database: before=%#v after=%#v", databaseBefore, databaseAfter)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := root.root.Lstat(filepath.FromSlash(databasePath + suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("published verifier created SQLite sidecar %s: %v", suffix, err)
		}
	}
}
