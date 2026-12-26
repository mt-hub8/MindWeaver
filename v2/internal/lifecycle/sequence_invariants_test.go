package lifecycle

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/ncruces/go-sqlite3"
	sqliteDriver "github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

func (harness *knowledgeSequenceHarness) assertLight(t *testing.T, step int) {
	t.Helper()
	listed, err := harness.workbench.ListDocuments(t.Context(), knowledgeSequenceLimit)
	if err != nil {
		sequenceFatal(t, step, "list documents: %v", err)
	}
	wantDocuments := make(map[string]*knowledgeSequenceDocument, len(harness.documents))
	wantReferences := 0
	for index := range harness.documents {
		document := &harness.documents[index]
		if document.exists {
			wantDocuments[document.upload.DocumentID] = document
			wantReferences++
		}
	}
	if wantReferences != harness.blobReferences || len(listed) != len(wantDocuments) {
		sequenceFatal(t, step, "model/list counts documents=%d/%d references=%d/%d", len(listed), len(wantDocuments), harness.blobReferences, wantReferences)
	}
	for _, view := range listed {
		document, expected := wantDocuments[view.ID]
		if !expected {
			sequenceFatal(t, step, "unexpected listed document %q", view.ID)
		}
		if view.Title != document.title || view.Status != document.lifecycle || view.Revision != document.revision ||
			view.IngestionJobID != document.upload.JobID || view.IngestionStatus != document.jobStatus ||
			view.IngestionAttempt != document.jobAttempt || view.IngestionMaxAttempts != document.jobMax ||
			view.IngestionErrorCode != "" {
			sequenceFatal(t, step, "document projection = %#v, model=%#v", view, *document)
		}
		wantActiveRevision := ""
		if document.jobStatus == store.JobSucceeded {
			wantActiveRevision = document.upload.RevisionID
		}
		if view.ActiveRevisionID != wantActiveRevision {
			sequenceFatal(t, step, "active revision = %q, want %q", view.ActiveRevisionID, wantActiveRevision)
		}
		job, err := harness.workbench.GetJob(t.Context(), document.upload.JobID)
		if err != nil {
			sequenceFatal(t, step, "job projection = %#v, err=%v, model=%#v", job, err, *document)
		}
		harness.assertJob(t, step, document, job)
		delete(wantDocuments, view.ID)
	}
	if len(wantDocuments) != 0 {
		sequenceFatal(t, step, "missing modeled documents %#v", wantDocuments)
	}
	for _, retired := range harness.retired {
		if _, err := harness.workbench.GetDocument(t.Context(), retired.DocumentID); !errors.Is(err, store.ErrNotFound) {
			sequenceFatal(t, step, "retired document %q error = %v", retired.DocumentID, err)
		}
		if _, err := harness.workbench.GetJob(t.Context(), retired.JobID); !errors.Is(err, store.ErrNotFound) {
			sequenceFatal(t, step, "retired job %q error = %v", retired.JobID, err)
		}
	}
	harness.assertLightMembership(t, step)
	harness.assertLightBlobAndPurge(t, step)
	harness.assertSearch(t, step)
}

func (harness *knowledgeSequenceHarness) assertJob(t *testing.T, step int, document *knowledgeSequenceDocument, job store.Job) {
	t.Helper()
	if job.ID != document.upload.JobID || job.Kind != store.IngestDocumentJobKind ||
		job.Status != document.jobStatus || job.Attempt != document.jobAttempt ||
		job.MaxAttempts != document.jobMax || !job.RunAfter.Equal(document.jobRunAfter) ||
		!job.CreatedAt.Equal(document.jobCreatedAt) || job.CancelRequested || job.ErrorCode != "" ||
		job.LeaseOwner != "" || job.LeaseToken != "" || job.LeaseExpiresAt != nil {
		sequenceFatal(t, step, "job projection = %#v, model=%#v", job, *document)
	}
}

func (harness *knowledgeSequenceHarness) assertLightMembership(t *testing.T, step int) {
	t.Helper()
	page, err := harness.workbench.ListCollectionMembersPage(t.Context(), harness.collectionID, knowledgeSequenceLimit, nil)
	if err != nil || page.Next != nil || page.Collection.ID != harness.collectionID || page.Collection.Revision != harness.collectionRevision {
		sequenceFatal(t, step, "collection member page = %#v, err=%v", page, err)
	}
	want := make(map[string]bool, len(harness.documents))
	for index := range harness.documents {
		document := &harness.documents[index]
		if document.exists && document.member {
			want[document.upload.DocumentID] = true
		}
	}
	if len(page.Members) != len(want) {
		sequenceFatal(t, step, "collection member count = %d, want %d", len(page.Members), len(want))
	}
	for _, member := range page.Members {
		if !want[member.Document.ID] {
			sequenceFatal(t, step, "unexpected collection member %q", member.Document.ID)
		}
		delete(want, member.Document.ID)
	}
	if len(want) != 0 {
		sequenceFatal(t, step, "missing collection members %#v", want)
	}
}

func (harness *knowledgeSequenceHarness) assertLightBlobAndPurge(t *testing.T, step int) {
	t.Helper()
	references, err := harness.database.ReferencedBlobIDs(t.Context(), knowledgeSequenceLimit)
	if err != nil {
		sequenceFatal(t, step, "referenced blobs: %v", err)
	}
	if harness.blobReferences == 0 {
		if len(references) != 0 {
			sequenceFatal(t, step, "referenced blobs = %#v, want none", references)
		}
	} else if len(references) != 1 || references[0] != harness.sharedBlobID {
		sequenceFatal(t, step, "referenced blobs = %#v, want shared blob", references)
	}
	pending, err := harness.database.PendingBlobDeletes(t.Context(), knowledgeSequenceLimit)
	if err != nil {
		sequenceFatal(t, step, "pending blob deletes: %v", err)
	}
	if !harness.blobCandidate {
		if len(pending) != 0 {
			sequenceFatal(t, step, "pending blobs = %#v, want none", pending)
		}
	} else if len(pending) != 1 || pending[0].BlobID != harness.sharedBlobID ||
		pending[0].Attempts != 0 || pending[0].LastErrorCode != "" {
		sequenceFatal(t, step, "pending referenced blob = %#v", pending)
	}
	purges, err := harness.lifecycle.ListPurges(t.Context(), knowledgeSequenceLimit, nil)
	if err != nil || purges.Next != nil || len(purges.Purges) != 0 {
		sequenceFatal(t, step, "list purges = %#v, err=%v", purges, err)
	}
}

func (harness *knowledgeSequenceHarness) assertFull(t *testing.T, step int) {
	t.Helper()
	if err := harness.database.IntegrityCheck(t.Context()); err != nil {
		sequenceFatal(t, step, "SQLite/FK/FTS integrity: %v", err)
	}
	harness.assertRawDatabaseCounts(t, step)
	harness.assertFilesystem(t, step)
}

func (harness *knowledgeSequenceHarness) assertSearch(t *testing.T, step int) {
	t.Helper()
	wantGlobal := make(map[string]string, len(harness.documents))
	wantScoped := make(map[string]string, len(harness.documents))
	for index := range harness.documents {
		document := &harness.documents[index]
		if document.exists && document.lifecycle == "active" && document.jobStatus == store.JobSucceeded {
			wantGlobal[document.upload.DocumentID] = document.upload.RevisionID
			if document.member {
				wantScoped[document.upload.DocumentID] = document.upload.RevisionID
			}
		}
	}
	hits, err := harness.workbench.Search(t.Context(), "lifecycle anchor", knowledgeSequenceLimit)
	if err != nil {
		sequenceFatal(t, step, "global search: %v", err)
	}
	assertKnowledgeSequenceHits(t, step, hits, wantGlobal, false)
	hits, err = harness.workbench.SearchCollection(t.Context(), harness.collectionID, "lifecycle anchor", knowledgeSequenceLimit)
	if err != nil {
		sequenceFatal(t, step, "collection search: %v", err)
	}
	assertKnowledgeSequenceHits(t, step, hits, wantScoped, true)
}

func assertKnowledgeSequenceHits(t *testing.T, step int, hits []store.ChunkHit, want map[string]string, scoped bool) {
	t.Helper()
	if len(hits) != len(want) {
		sequenceFatal(t, step, "search scoped=%t hits=%#v, want=%#v", scoped, hits, want)
	}
	for _, hit := range hits {
		revision, expected := want[hit.DocumentID]
		if !expected || hit.RevisionID != revision {
			sequenceFatal(t, step, "search scoped=%t unexpected hit %#v", scoped, hit)
		}
		delete(want, hit.DocumentID)
	}
	if len(want) != 0 {
		sequenceFatal(t, step, "search scoped=%t missing hits %#v", scoped, want)
	}
}

func (harness *knowledgeSequenceHarness) assertRawDatabaseCounts(t *testing.T, step int) {
	t.Helper()
	exists, succeeded, members, trashed := 0, 0, 0, 0
	for index := range harness.documents {
		document := &harness.documents[index]
		if document.exists {
			exists++
			if document.jobStatus == store.JobSucceeded {
				succeeded++
			}
			if document.member {
				members++
			}
			if document.lifecycle == "trashed" {
				trashed++
			}
		}
	}
	candidates := 0
	if harness.blobCandidate {
		candidates = 1
	}
	want := map[string]int{
		"documents":            exists,
		"document_revisions":   exists,
		"document_ingestions":  exists,
		"jobs":                 exists,
		"chunks":               succeeded,
		"collections":          1,
		"collection_documents": members,
		"document_lifecycle":   trashed,
		"document_purges":      0,
		"document_purge_blobs": 0,
		"blob_gc_candidates":   candidates,
	}
	database := openKnowledgeSequenceReadOnlyDatabase(t, harness.databasePath)
	defer database.Close()
	tx, err := database.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		sequenceFatal(t, step, "begin read-only count snapshot: %v", err)
	}
	defer tx.Rollback()
	for table, expected := range want {
		var count int
		if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			sequenceFatal(t, step, "count %s: %v", table, err)
		}
		if count != expected {
			sequenceFatal(t, step, "%s rows = %d, want %d", table, count, expected)
		}
	}
	if err := tx.Commit(); err != nil {
		sequenceFatal(t, step, "commit read-only count snapshot: %v", err)
	}
}

func openKnowledgeSequenceReadOnlyDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve sequence database: %v", err)
	}
	segments := strings.Split(filepath.ToSlash(absolute), "/")
	for index := range segments {
		segments[index] = url.PathEscape(segments[index])
	}
	dsn := (&url.URL{Scheme: "file", Opaque: strings.Join(segments, "/"), RawQuery: "mode=ro"}).String()
	database, err := sqliteDriver.Open(dsn, func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(time.Second); err != nil {
			return err
		}
		if err := fts5.Register(connection); err != nil {
			return err
		}
		for _, statement := range []string{"PRAGMA foreign_keys=ON", "PRAGMA trusted_schema=OFF", "PRAGMA query_only=ON"} {
			if err := connection.Exec(statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("open read-only sequence database: %v", err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(t.Context()); err != nil {
		_ = database.Close()
		t.Fatalf("connect read-only sequence database: %v", err)
	}
	return database
}

func (harness *knowledgeSequenceHarness) assertFilesystem(t *testing.T, step int) {
	t.Helper()
	objectPath := harness.objectPath()
	info, err := os.Lstat(objectPath)
	switch harness.objectShape {
	case sequenceObjectAbsent:
		if !errors.Is(err, os.ErrNotExist) {
			sequenceFatal(t, step, "absent object lstat error = %v", err)
		}
	case sequenceObjectFile:
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			sequenceFatal(t, step, "object file info = %#v, err=%v", info, err)
		}
		id, parseErr := blob.ParseID(harness.sharedBlobID)
		if parseErr != nil {
			sequenceFatal(t, step, "parse shared blob ID: %v", parseErr)
		}
		file, openErr := harness.blobs.Open(id)
		if openErr != nil {
			sequenceFatal(t, step, "open modeled blob: %v", openErr)
		}
		content, readErr := io.ReadAll(io.LimitReader(file, int64(len(harness.sharedContent)+1)))
		closeErr := file.Close()
		if readErr != nil || closeErr != nil || !bytes.Equal(content, harness.sharedContent) {
			sequenceFatal(t, step, "modeled blob content=%q read=%v close=%v", content, readErr, closeErr)
		}
	}
	leaves := 0
	objectsRoot := filepath.Join(harness.blobRoot, "objects", "sha256")
	if err := filepath.WalkDir(objectsRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("object tree contains a symlink")
		}
		relative, err := filepath.Rel(objectsRoot, path)
		if err != nil || relative == "." {
			return err
		}
		parts := strings.Split(filepath.ToSlash(relative), "/")
		if len(parts) == 1 && entry.IsDir() {
			return nil
		}
		if filepath.Clean(path) != filepath.Clean(objectPath) || len(parts) != 2 {
			return fmt.Errorf("unexpected object-tree leaf %q", entry.Name())
		}
		leaves++
		if entry.IsDir() {
			return filepath.SkipDir
		}
		if !info.Mode().IsRegular() {
			return errors.New("object tree contains a non-regular leaf")
		}
		return nil
	}); err != nil {
		sequenceFatal(t, step, "walk object tree: %v", err)
	}
	wantLeaves := 0
	if harness.objectShape != sequenceObjectAbsent {
		wantLeaves = 1
	}
	if leaves != wantLeaves {
		sequenceFatal(t, step, "object-tree leaves = %d, want %d", leaves, wantLeaves)
	}
	staging, err := os.ReadDir(filepath.Join(harness.blobRoot, "staging"))
	if err != nil || len(staging) != 0 {
		sequenceFatal(t, step, "staging entries = %d, err=%v", len(staging), err)
	}
}

func (harness *knowledgeSequenceHarness) objectPath() string {
	digest := strings.TrimPrefix(harness.sharedBlobID, "sha256:")
	return filepath.Join(harness.blobRoot, "objects", "sha256", digest[:2], digest[2:])
}

func sequenceFatal(t *testing.T, step int, format string, arguments ...any) {
	t.Helper()
	arguments = append([]any{step}, arguments...)
	t.Fatalf("operation step %d: "+format, arguments...)
}
