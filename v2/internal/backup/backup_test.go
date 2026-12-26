//go:build windows

package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
	"github.com/ncruces/go-sqlite3"
	sqliteDriver "github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
	"golang.org/x/sys/windows"
)

type backupFixture struct {
	root        string
	vaultRoot   string
	database    *store.Store
	blobs       *blob.Store
	workbench   *workbench.Service
	coordinator *Coordinator
}

type cancelAfterChecksContext struct {
	context.Context
	remaining atomic.Int64
}

func newCancelAfterChecksContext(parent context.Context, checks int64) *cancelAfterChecksContext {
	ctx := &cancelAfterChecksContext{Context: parent}
	ctx.remaining.Store(checks)
	return ctx
}

func (ctx *cancelAfterChecksContext) Err() error {
	if ctx.remaining.Add(-1) <= 0 {
		return context.Canceled
	}
	return ctx.Context.Err()
}

func newBackupFixture(t *testing.T) *backupFixture {
	t.Helper()
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "active-vault")
	if err := os.Mkdir(vaultRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(t.Context(), filepath.Join(vaultRoot, "live.db"), store.Options{BusyTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	blobs, err := blob.OpenStore(filepath.Join(vaultRoot, "live-blobs"))
	if err != nil {
		t.Fatal(err)
	}
	workbenchService, err := workbench.New(database, blobs)
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := New(database, blobs, vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = coordinator.Close() })
	return &backupFixture{root, vaultRoot, database, blobs, workbenchService, coordinator}
}

func newOwnerOnlyVerifyScratch(t *testing.T, source string) string {
	t.Helper()
	scratch, err := prepareStartupVerifyScratchAt(source, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return scratch
}

func TestCoordinatorRetainsActiveVaultIdentityUntilClose(t *testing.T) {
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "active-vault")
	if err := os.Mkdir(vaultRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(t.Context(), filepath.Join(vaultRoot, "live.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.OpenStore(filepath.Join(vaultRoot, "live-blobs"))
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	coordinator, err := New(database, blobs, vaultRoot)
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}

	moved := filepath.Join(root, "moved-active-vault")
	if err := os.Rename(vaultRoot, moved); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		_ = coordinator.Close()
		_ = database.Close()
		t.Fatalf("rename while coordinator retains active identity error = %v, want sharing violation", err)
	}
	if err := coordinator.Close(); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(vaultRoot, moved); err != nil {
		t.Fatalf("rename after coordinator and database close: %v", err)
	}
}

func TestCoordinatorCloseWaitsForInFlightOperation(t *testing.T) {
	fixture := newBackupFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	hookErr := errors.New("stop after overlap check")
	operationDone := make(chan error, 1)
	go func() {
		_, err := fixture.coordinator.create(
			t.Context(),
			filepath.Join(fixture.root, "blocked-backup"),
			publicationHooks{afterOverlapCheck: func(*destinationTarget) error {
				close(entered)
				<-release
				return hookErr
			}},
		)
		operationDone <- err
	}()
	<-entered

	closeDone := make(chan error, 1)
	go func() { closeDone <- fixture.coordinator.Close() }()
	select {
	case err := <-closeDone:
		close(release)
		t.Fatalf("Close returned before the in-flight operation released its read lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-operationDone; !errors.Is(err, hookErr) {
		t.Fatalf("operation error = %v, want hook error", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.coordinator.Create(t.Context(), filepath.Join(fixture.root, "after-close")); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("Create after Close error = %v, want deterministic not-initialized failure", err)
	}
}

func TestCreateValidatesFixedLocalDestinationBeforeFirstWrite(t *testing.T) {
	fixture := newBackupFixture(t)
	destination := filepath.Join(fixture.root, "unsafe-media-backup")
	validated := false

	_, err := fixture.coordinator.create(t.Context(), destination, publicationHooks{
		validateCreateDestination: func(*retainedDirectory) error {
			validated = true
			return vault.ErrUnsafeMedia
		},
	})
	if !validated || !errors.Is(err, vault.ErrUnsafeMedia) {
		t.Fatalf("Create validation = %t, error = %v, want fixed-local rejection", validated, err)
	}
	if _, statErr := os.Lstat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("destination exists after validation rejection: %v", statErr)
	}
	page, listErr := ListResidues(t.Context(), fixture.root, 10)
	if listErr != nil || len(page.Items) != 0 {
		t.Fatalf("residues after validation rejection = %+v, %v", page, listErr)
	}
}

func TestCreateRejectsManagedStagingAncestorBeforeFirstWrite(t *testing.T) {
	fixture := newBackupFixture(t)
	managed := filepath.Join(fixture.root, strings.ToUpper(stagingPrefix)+"ancestor")
	if err := os.Mkdir(managed, 0o700); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(managed, "must-not-survive-cleanup")
	if _, err := fixture.coordinator.Create(t.Context(), destination); err == nil {
		t.Fatal("Create accepted a destination inside a managed staging namespace")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed-ancestor rejection wrote destination: %v", err)
	}
}

func TestCreateDiskFullBeforePublicationLeavesOnlyRecoverableOwnedResidue(t *testing.T) {
	fixture := newBackupFixture(t)
	fixture.addDocument(t, "disk-full", "disk full backup residue")
	destination := filepath.Join(fixture.root, "disk-full-backup")

	_, err := fixture.coordinator.create(t.Context(), destination, publicationHooks{
		afterStagingCloseBeforeRename: func(string) error { return windows.ERROR_DISK_FULL },
	})
	if !errors.Is(err, windows.ERROR_DISK_FULL) || !errors.Is(err, ErrCleanupResidual) {
		t.Fatalf("Create disk-full error = %v, want disk full plus cleanup residue", err)
	}
	if _, statErr := os.Lstat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("destination exists after disk-full failure: %v", statErr)
	}
	page, listErr := ListResidues(t.Context(), fixture.root, 10)
	if listErr != nil || len(page.Items) != 1 || page.Items[0].Kind != "backup" ||
		page.Items[0].State != ResidueStateStaging {
		t.Fatalf("disk-full residue = %+v, %v", page, listErr)
	}
	if err := fixture.coordinator.RecoverResidue(t.Context(), fixture.root, page.Items[0]); err != nil {
		t.Fatalf("recover disk-full residue: %v", err)
	}
	if after, err := ListResidues(t.Context(), fixture.root, 10); err != nil || len(after.Items) != 0 {
		t.Fatalf("residue remains after disk-full recovery = %+v, %v", after, err)
	}
}

func (fixture *backupFixture) addDocument(t *testing.T, key, content string) workbench.UploadResult {
	t.Helper()
	return fixture.addDocumentContext(t.Context(), key, content, func(err error) { t.Fatal(err) })
}

func (fixture *backupFixture) addDocumentContext(ctx context.Context, key, content string, fail func(error)) workbench.UploadResult {
	upload, err := fixture.workbench.Upload(ctx, workbench.UploadRequest{
		IdempotencyKey: key,
		Title:          "Backup " + key,
		Filename:       key + ".txt",
		Source:         strings.NewReader(content),
	})
	if err != nil {
		fail(fmt.Errorf("upload %s: %w", key, err))
		return workbench.UploadResult{}
	}
	job, err := fixture.workbench.RunOne(ctx, "backup-writer", time.Minute)
	if err != nil || job.Status != store.JobSucceeded {
		fail(fmt.Errorf("run %s: status=%s error=%w", key, job.Status, err))
		return workbench.UploadResult{}
	}
	return upload
}

func TestBackupUnderWritesRestoresSnapshotAndEveryBlob(t *testing.T) {
	fixture := newBackupFixture(t)
	seed := fixture.addDocument(t, "seed", "seed backup consistency searchable phrase")

	writerContext := t.Context()
	firstWrite := make(chan struct{})
	writerDone := make(chan error, 1)
	var writes atomic.Int64
	go func() {
		for index := 0; index < 100; index++ {
			if err := writerContext.Err(); err != nil {
				writerDone <- nil
				return
			}
			var writeErr error
			fixture.addDocumentContext(writerContext, fmt.Sprintf("concurrent-%02d", index),
				fmt.Sprintf("concurrent backup payload number %02d", index),
				func(err error) { writeErr = err })
			if writeErr != nil {
				writerDone <- writeErr
				return
			}
			if writes.Add(1) == 1 {
				close(firstWrite)
			}
		}
		writerDone <- nil
	}()
	<-firstWrite

	backupPath := filepath.Join(fixture.root, "backup-under-writes")
	manifest, err := fixture.coordinator.Create(t.Context(), backupPath)
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	if err := <-writerDone; err != nil {
		t.Fatalf("concurrent writer: %v", err)
	}
	if writes.Load() == 0 {
		t.Fatal("concurrent writer made no progress")
	}
	if len(manifest.Blobs) == 0 || manifest.Database.Path != databasePath {
		t.Fatalf("manifest = %#v", manifest)
	}

	restoredPath := filepath.Join(fixture.root, "restored-vault")
	if err := fixture.coordinator.Restore(t.Context(), backupPath, restoredPath); err != nil {
		t.Fatalf("restore: %v", err)
	}
	owned, err := vault.Open(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer owned.Close()
	restoredDatabase, err := store.Open(t.Context(), filepath.Join(owned.Paths().Data, store.DatabaseFileName), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDatabase.Close()
	restoredBlobStore, err := blob.OpenStore(owned.Paths().Blobs)
	if err != nil {
		t.Fatal(err)
	}
	restoredWorkbench, err := workbench.New(restoredDatabase, restoredBlobStore)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := restoredWorkbench.Search(t.Context(), "consistency", 10)
	if err != nil || len(hits) != 1 || hits[0].DocumentID != seed.DocumentID {
		t.Fatalf("restored seed search = %#v, err=%v", hits, err)
	}
	for _, artifact := range manifest.Blobs {
		id, err := blob.ParseID(artifact.BlobID)
		if err != nil {
			t.Fatal(err)
		}
		file, err := restoredBlobStore.Open(id)
		if err != nil {
			t.Fatalf("open restored blob %s: %v", id, err)
		}
		_ = file.Close()
	}
}

func seedBackupAsk(t *testing.T, database *store.Store, conversationID string) {
	t.Helper()
	if _, err := database.SaveOllamaConfig(t.Context(), store.SaveOllamaConfigParams{
		ExpectedVersion: 0,
		Endpoint:        "http://127.0.0.1:11434",
		Model:           "backup-test-model",
		Timeout:         time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateConversation(t.Context(), conversationID, "Backup history"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginAsk(t.Context(), store.BeginAskParams{
		ConversationID:   conversationID,
		ExpectedRevision: 0,
		IdempotencyKey:   "key-" + conversationID,
		RequestHash:      strings.Repeat("a", 64),
		UserMessageID:    "user-" + conversationID,
		AnswerMessageID:  "answer-" + conversationID,
		Question:         "local backup question",
	}); err != nil {
		t.Fatal(err)
	}
}

func mutateBackupSQLite(t *testing.T, path string, deleteJournal bool, query string, args ...any) {
	t.Helper()
	dsn, err := verificationSQLiteURI(path)
	if err != nil {
		t.Fatal(err)
	}
	database, err := sqliteDriver.Open(dsn, func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(5 * time.Second); err != nil {
			return err
		}
		if err := connection.Exec("PRAGMA foreign_keys=ON"); err != nil {
			return err
		}
		if deleteJournal {
			if err := connection.Exec("PRAGMA journal_mode=DELETE"); err != nil {
				return err
			}
		}
		return fts5.Register(connection)
	})
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if _, err := database.ExecContext(t.Context(), query, args...); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if deleteJournal {
		if err := removeSQLiteSidecars(path); err != nil {
			t.Fatal(err)
		}
	}
}

func assertStructurallyValidCanonicalCorruption(t *testing.T, path string) {
	t.Helper()
	database, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.IntegrityCheck(t.Context()); err != nil {
		_ = database.Close()
		t.Fatalf("mutated candidate must remain SQLite/FK/FTS valid: %v", err)
	}
	if err := database.CanonicalConsistencyCheck(t.Context()); !errors.Is(err, store.ErrCanonicalConsistency) {
		_ = database.Close()
		t.Fatalf("mutated candidate canonical error = %v, want ErrCanonicalConsistency", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := removeSQLiteSidecars(path); err != nil {
		t.Fatal(err)
	}
}

func rewriteManifest(t *testing.T, root string, manifest Manifest) {
	t.Helper()
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifestFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mutateJSONObject(t *testing.T, data []byte, mutate func(map[string]json.RawMessage)) []byte {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	mutate(object)
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func mutateNestedJSONObject(t *testing.T, data []byte, field string, mutate func(map[string]json.RawMessage)) []byte {
	t.Helper()
	return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
		object[field] = mutateJSONObject(t, object[field], mutate)
	})
}

func mutateBlobJSONObject(t *testing.T, data []byte, index int, mutate func(map[string]json.RawMessage)) []byte {
	t.Helper()
	return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
		var blobs []json.RawMessage
		if err := json.Unmarshal(object["blobs"], &blobs); err != nil {
			t.Fatal(err)
		}
		blobs[index] = mutateJSONObject(t, blobs[index], mutate)
		encoded, err := json.Marshal(blobs)
		if err != nil {
			t.Fatal(err)
		}
		object["blobs"] = encoded
	})
}
