package lifecycle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
)

func newKnowledgeSequenceHarness(t *testing.T) *knowledgeSequenceHarness {
	t.Helper()
	root := t.TempDir()
	content := []byte("shared knowledge lifecycle anchor durable source")
	digest := sha256.Sum256(content)
	harness := &knowledgeSequenceHarness{
		databasePath:  filepath.Join(root, "mindweaver.sqlite3"),
		blobRoot:      filepath.Join(root, "blobs"),
		sharedContent: append([]byte(nil), content...),
		sharedBlobID:  "sha256:" + hex.EncodeToString(digest[:]),
		documents: [2]knowledgeSequenceDocument{
			{key: "sequence-alpha", title: "Sequence alpha", filename: "alpha.txt"},
			{key: "sequence-beta", title: "Sequence beta", filename: "beta.md"},
		},
	}
	t.Cleanup(func() {
		if harness.database != nil {
			if err := harness.database.Close(); err != nil {
				t.Errorf("close sequence database: %v", err)
			}
			harness.database = nil
		}
	})
	harness.open(t)
	collection, created, err := harness.workbench.CreateCollectionIdempotent(
		t.Context(), "sequence-collection-command", "Sequence collection",
	)
	if err != nil || !created || collection.Revision <= knowledgeSequenceStaleRev {
		t.Fatalf("create sequence collection = %#v, created=%t, err=%v", collection, created, err)
	}
	harness.collectionID = collection.ID
	harness.collectionRevision = collection.Revision
	return harness
}

func (harness *knowledgeSequenceHarness) cover(outcome knowledgeSequenceOutcome) {
	if harness.outcomes != nil {
		harness.outcomes[outcome] = struct{}{}
	}
}

func (harness *knowledgeSequenceHarness) open(t *testing.T) {
	t.Helper()
	database, err := store.Open(t.Context(), harness.databasePath, store.Options{
		BusyTimeout: time.Second,
		Connections: 2,
	})
	if err != nil {
		t.Fatalf("open sequence database: %v", err)
	}
	blobs, err := blob.OpenStore(harness.blobRoot)
	if err != nil {
		_ = database.Close()
		t.Fatalf("open sequence blob store: %v", err)
	}
	workbenchService, err := workbench.New(database, blobs)
	if err != nil {
		_ = database.Close()
		t.Fatalf("create sequence workbench: %v", err)
	}
	lifecycleService, err := New(database, blobs)
	if err != nil {
		_ = database.Close()
		t.Fatalf("create sequence lifecycle: %v", err)
	}
	harness.database = database
	harness.blobs = blobs
	harness.workbench = workbenchService
	harness.lifecycle = lifecycleService
}

func (harness *knowledgeSequenceHarness) apply(t *testing.T, step int, word uint8) {
	t.Helper()
	document := &harness.documents[int(word&1)]
	action := word >> 1
	stale := action == sequenceRetryStale || action == sequenceTrashStale ||
		action == sequenceRestoreStale || action == sequencePurgeStale
	switch action {
	case sequenceUpload:
		harness.upload(t, step, document, false)
	case sequenceConflictUpload:
		harness.upload(t, step, document, true)
	case sequenceRunOne:
		harness.runOne(t, step)
	case sequenceCancel:
		harness.cancel(t, step, document)
	case sequenceRetryCurrent, sequenceRetryStale:
		harness.retry(t, step, document, stale)
	case sequenceTrashCurrent, sequenceTrashStale:
		harness.trash(t, step, document, stale)
	case sequenceRestoreCurrent, sequenceRestoreStale:
		harness.restore(t, step, document, stale)
	case sequencePurgeCurrent, sequencePurgeStale:
		harness.purge(t, step, document, stale)
	case sequenceAddMember:
		harness.mutateMembership(t, step, document, true)
	case sequenceRemoveMember:
		harness.mutateMembership(t, step, document, false)
	case sequenceReopen:
		harness.reopenServices(t, step)
	case sequenceSweep:
		harness.sweep(t, step)
	}
}

func (harness *knowledgeSequenceHarness) upload(t *testing.T, step int, document *knowledgeSequenceDocument, conflicting bool) {
	t.Helper()
	if conflicting && !document.exists {
		return
	}
	title := document.title
	if conflicting {
		title += " conflict"
	}
	result, err := harness.workbench.Upload(t.Context(), workbench.UploadRequest{
		IdempotencyKey: document.key,
		Title:          title,
		Filename:       document.filename,
		Source:         bytes.NewReader(harness.sharedContent),
	})
	if conflicting {
		if !errors.Is(err, store.ErrIdempotencyConflict) {
			sequenceFatal(t, step, "conflicting upload error = %v, want idempotency conflict", err)
		}
		harness.blobCandidate = true
		harness.cover(sequenceOutcomeUploadConflict)
		return
	}
	if err != nil {
		sequenceFatal(t, step, "upload: %v", err)
	}
	if document.exists {
		if result.Created || result.DocumentID != document.upload.DocumentID ||
			result.RevisionID != document.upload.RevisionID || result.JobID != document.upload.JobID ||
			result.BlobID != document.upload.BlobID {
			sequenceFatal(t, step, "exact upload replay = %#v, want %#v", result, document.upload)
		}
		harness.cover(sequenceOutcomeUploadReplayed)
	} else {
		if !result.Created || result.BlobID != harness.sharedBlobID {
			sequenceFatal(t, step, "new upload = %#v, want created shared blob %q", result, harness.sharedBlobID)
		}
		view, viewErr := harness.workbench.GetDocument(t.Context(), result.DocumentID)
		job, jobErr := harness.workbench.GetJob(t.Context(), result.JobID)
		if viewErr != nil || jobErr != nil || view.Status != "active" || view.Revision <= knowledgeSequenceStaleRev ||
			view.ActiveRevisionID != "" || job.RunAfter.IsZero() || job.CreatedAt.IsZero() {
			sequenceFatal(t, step, "new upload projections view=%#v/%v job=%#v/%v", view, viewErr, job, jobErr)
		}
		document.exists = true
		document.upload = result
		document.jobStatus = store.JobQueued
		document.jobAttempt = 0
		document.jobMax = 3
		document.jobRunAfter = job.RunAfter
		document.jobCreatedAt = job.CreatedAt
		document.lifecycle = "active"
		document.revision = view.Revision
		document.member = false
		harness.blobReferences++
		harness.objectShape = sequenceObjectFile
		harness.assertJob(t, step, document, job)
		harness.cover(sequenceOutcomeUploadCreated)
	}
	harness.blobCandidate = false
}

func (harness *knowledgeSequenceHarness) runOne(t *testing.T, step int) {
	t.Helper()
	expectedIndex := -1
	for index := range harness.documents {
		document := &harness.documents[index]
		if !document.exists || document.jobStatus != store.JobQueued {
			continue
		}
		if expectedIndex < 0 || sequenceJobBefore(document, &harness.documents[expectedIndex]) {
			expectedIndex = index
		}
	}
	job, err := harness.workbench.RunOne(t.Context(), "sequence-worker", time.Minute)
	if expectedIndex < 0 {
		if !errors.Is(err, store.ErrNoRunnableJob) {
			sequenceFatal(t, step, "run with no queued job = %#v, err=%v", job, err)
		}
		harness.cover(sequenceOutcomeRunEmpty)
		return
	}
	expected := &harness.documents[expectedIndex]
	wantAttempt := expected.jobAttempt + 1
	if err != nil || job.ID != expected.upload.JobID || job.Status != store.JobSucceeded ||
		job.Attempt != wantAttempt || job.MaxAttempts != expected.jobMax || job.CancelRequested ||
		job.LeaseOwner != "" || job.LeaseToken != "" || job.LeaseExpiresAt != nil || job.ErrorCode != "" {
		sequenceFatal(t, step, "run = %#v, err=%v, want job %q", job, err, expected.upload.JobID)
	}
	view, err := harness.workbench.GetDocument(t.Context(), expected.upload.DocumentID)
	if err != nil || view.Revision <= expected.revision || view.ActiveRevisionID != expected.upload.RevisionID {
		sequenceFatal(t, step, "post-run document = %#v, err=%v", view, err)
	}
	expected.jobStatus = store.JobSucceeded
	expected.jobAttempt = wantAttempt
	expected.revision = view.Revision
	harness.cover(sequenceOutcomeRunSucceeded)
}

func sequenceJobBefore(left, right *knowledgeSequenceDocument) bool {
	if !left.jobRunAfter.Equal(right.jobRunAfter) {
		return left.jobRunAfter.Before(right.jobRunAfter)
	}
	if !left.jobCreatedAt.Equal(right.jobCreatedAt) {
		return left.jobCreatedAt.Before(right.jobCreatedAt)
	}
	return left.upload.JobID < right.upload.JobID
}

func (harness *knowledgeSequenceHarness) cancel(t *testing.T, step int, document *knowledgeSequenceDocument) {
	t.Helper()
	if !document.exists {
		return
	}
	wasQueued := document.jobStatus == store.JobQueued
	want := document.jobStatus
	if want == store.JobQueued {
		want = store.JobCancelled
	}
	if err := harness.workbench.CancelJob(t.Context(), document.upload.JobID); err != nil {
		sequenceFatal(t, step, "cancel: %v", err)
	}
	document.jobStatus = want
	if wasQueued {
		harness.cover(sequenceOutcomeCancelQueued)
	} else {
		harness.cover(sequenceOutcomeCancelUnchanged)
	}
}

func (harness *knowledgeSequenceHarness) retry(t *testing.T, step int, document *knowledgeSequenceDocument, stale bool) {
	t.Helper()
	if !document.exists {
		return
	}
	expectedRevision := document.revision
	if stale {
		expectedRevision = knowledgeSequenceStaleRev
	}
	beforeRevision := document.revision
	wantError := error(nil)
	wantChanged := false
	wantStatus := document.jobStatus
	switch document.jobStatus {
	case store.JobQueued:
	case store.JobCancelled:
		if stale {
			wantError = store.ErrRevisionConflict
		} else {
			wantChanged = true
			wantStatus = store.JobQueued
		}
	case store.JobSucceeded:
		wantError = store.ErrIngestionRetryConflict
	default:
		sequenceFatal(t, step, "model has unsupported retry status %q", document.jobStatus)
	}
	result, changed, err := harness.workbench.RetryDocumentIngestion(t.Context(), document.upload.DocumentID, expectedRevision)
	if wantError != nil {
		if !errors.Is(err, wantError) || changed {
			sequenceFatal(t, step, "retry stale=%t = %#v, changed=%t, err=%v, want %v", stale, result, changed, err, wantError)
		}
		if errors.Is(wantError, store.ErrRevisionConflict) {
			harness.cover(sequenceOutcomeRetryCancelledStale)
		} else {
			harness.cover(sequenceOutcomeRetryTerminalConflict)
		}
		return
	}
	wantAttempt := document.jobAttempt
	if wantChanged {
		wantAttempt = 0
	}
	if err != nil || changed != wantChanged || result.ID != document.upload.DocumentID ||
		result.IngestionStatus != wantStatus || result.IngestionAttempt != wantAttempt ||
		result.IngestionMaxAttempts != document.jobMax || result.IngestionErrorCode != "" {
		sequenceFatal(t, step, "retry stale=%t = %#v, changed=%t, err=%v", stale, result, changed, err)
	}
	if wantChanged {
		if result.Revision <= beforeRevision {
			sequenceFatal(t, step, "retry revision = %d, want > %d", result.Revision, beforeRevision)
		}
		document.revision = result.Revision
		document.jobStatus = wantStatus
		document.jobAttempt = 0
		job, jobErr := harness.workbench.GetJob(t.Context(), document.upload.JobID)
		if jobErr != nil {
			sequenceFatal(t, step, "read retried job: %v", jobErr)
		}
		document.jobRunAfter = job.RunAfter
		harness.assertJob(t, step, document, job)
		harness.cover(sequenceOutcomeRetryCancelledRequeued)
	} else if result.Revision != beforeRevision {
		sequenceFatal(t, step, "idempotent retry revision = %d, want %d", result.Revision, beforeRevision)
	} else {
		harness.cover(sequenceOutcomeRetryQueuedUnchanged)
	}
}

func (harness *knowledgeSequenceHarness) trash(t *testing.T, step int, document *knowledgeSequenceDocument, stale bool) {
	t.Helper()
	if !document.exists {
		return
	}
	expectedRevision := document.revision
	if stale {
		expectedRevision = knowledgeSequenceStaleRev
	}
	beforeRevision := document.revision
	wantError := error(nil)
	wantChanged := document.lifecycle == "active" && !stale
	if document.lifecycle == "active" && stale {
		wantError = store.ErrRevisionConflict
	}
	result, err := harness.lifecycle.TrashExpected(t.Context(), document.upload.DocumentID, expectedRevision)
	if wantError != nil {
		if !errors.Is(err, wantError) {
			sequenceFatal(t, step, "trash stale=%t error=%v, want %v", stale, err, wantError)
		}
		harness.cover(sequenceOutcomeTrashStaleConflict)
		return
	}
	if err != nil || result.Status != "trashed" {
		sequenceFatal(t, step, "trash stale=%t = %#v, err=%v", stale, result, err)
	}
	if wantChanged {
		if result.Revision <= beforeRevision {
			sequenceFatal(t, step, "trash revision = %d, want > %d", result.Revision, beforeRevision)
		}
		document.lifecycle = "trashed"
		document.revision = result.Revision
		harness.cover(sequenceOutcomeTrashChanged)
	} else if result.Revision != beforeRevision {
		sequenceFatal(t, step, "idempotent trash revision = %d, want %d", result.Revision, beforeRevision)
	} else {
		harness.cover(sequenceOutcomeTrashUnchanged)
	}
}

func (harness *knowledgeSequenceHarness) restore(t *testing.T, step int, document *knowledgeSequenceDocument, stale bool) {
	t.Helper()
	if !document.exists {
		return
	}
	expectedRevision := document.revision
	if stale {
		expectedRevision = knowledgeSequenceStaleRev
	}
	beforeRevision := document.revision
	wantError := error(nil)
	wantChanged := document.lifecycle == "trashed" && !stale
	if document.lifecycle == "trashed" && stale {
		wantError = store.ErrRevisionConflict
	}
	result, err := harness.lifecycle.RestoreExpected(t.Context(), document.upload.DocumentID, expectedRevision)
	if wantError != nil {
		if !errors.Is(err, wantError) {
			sequenceFatal(t, step, "restore stale=%t error=%v, want %v", stale, err, wantError)
		}
		harness.cover(sequenceOutcomeRestoreStaleConflict)
		return
	}
	if err != nil || result.Status != "active" {
		sequenceFatal(t, step, "restore stale=%t = %#v, err=%v", stale, result, err)
	}
	if wantChanged {
		if result.Revision <= beforeRevision {
			sequenceFatal(t, step, "restore revision = %d, want > %d", result.Revision, beforeRevision)
		}
		document.lifecycle = "active"
		document.revision = result.Revision
		harness.cover(sequenceOutcomeRestoreChanged)
	} else if result.Revision != beforeRevision {
		sequenceFatal(t, step, "idempotent restore revision = %d, want %d", result.Revision, beforeRevision)
	} else {
		harness.cover(sequenceOutcomeRestoreUnchanged)
	}
}

func (harness *knowledgeSequenceHarness) purge(t *testing.T, step int, document *knowledgeSequenceDocument, stale bool) {
	t.Helper()
	if !document.exists {
		return
	}
	expectedRevision := document.revision
	if stale {
		expectedRevision = knowledgeSequenceStaleRev
	}
	result, err := harness.lifecycle.PurgeExpected(t.Context(), document.upload.DocumentID, expectedRevision)
	if document.lifecycle == "active" {
		if !errors.Is(err, store.ErrLifecycleConflict) || result.DatabaseDeleted {
			sequenceFatal(t, step, "active purge stale=%t = %#v, err=%v", stale, result, err)
		}
		harness.cover(sequenceOutcomePurgeActiveConflict)
		return
	}
	if stale {
		if !errors.Is(err, store.ErrRevisionConflict) || result.DatabaseDeleted {
			sequenceFatal(t, step, "stale purge = %#v, err=%v", result, err)
		}
		harness.cover(sequenceOutcomePurgeStaleConflict)
		return
	}
	remainingReferences := harness.blobReferences - 1
	if err != nil || !result.DatabaseDeleted || !result.Complete || len(result.PendingBlobIDs) != 0 ||
		len(result.DeletedJobIDs) != 1 || result.DeletedJobIDs[0] != document.upload.JobID {
		sequenceFatal(t, step, "purge = %#v, err=%v", result, err)
	}
	if remainingReferences > 0 {
		if result.AllCandidateObjectsRemoved || len(result.RetainedSharedIDs) != 1 ||
			result.RetainedSharedIDs[0] != harness.sharedBlobID || len(result.DeletedBlobIDs) != 0 {
			sequenceFatal(t, step, "shared purge = %#v", result)
		}
		harness.cover(sequenceOutcomePurgeSharedRetained)
	} else if !result.AllCandidateObjectsRemoved || len(result.DeletedBlobIDs) != 1 ||
		result.DeletedBlobIDs[0] != harness.sharedBlobID || len(result.RetainedSharedIDs) != 0 {
		sequenceFatal(t, step, "last-reference purge = %#v", result)
	} else {
		harness.cover(sequenceOutcomePurgeLastDeleted)
	}
	harness.finishDocumentPurge(t, step, document)
}

func (harness *knowledgeSequenceHarness) finishDocumentPurge(t *testing.T, step int, document *knowledgeSequenceDocument) {
	t.Helper()
	wasMember := document.member
	oldCollectionRevision := harness.collectionRevision
	harness.retired = append(harness.retired, document.upload)
	document.exists = false
	document.jobStatus = ""
	document.jobAttempt = 0
	document.jobMax = 0
	document.jobRunAfter = time.Time{}
	document.jobCreatedAt = time.Time{}
	document.lifecycle = ""
	document.member = false
	harness.blobReferences--
	if harness.blobReferences < 0 {
		sequenceFatal(t, step, "negative modeled blob reference count")
	}
	if wasMember {
		collection, err := harness.database.GetCollection(t.Context(), harness.collectionID)
		if err != nil || collection.Revision <= oldCollectionRevision {
			sequenceFatal(t, step, "collection after member purge = %#v, err=%v", collection, err)
		}
		harness.collectionRevision = collection.Revision
	}
	harness.blobCandidate = false
	if harness.blobReferences == 0 {
		harness.objectShape = sequenceObjectAbsent
	} else {
		harness.objectShape = sequenceObjectFile
	}
}

func (harness *knowledgeSequenceHarness) mutateMembership(t *testing.T, step int, document *knowledgeSequenceDocument, add bool) {
	t.Helper()
	if !document.exists {
		return
	}
	beforeRevision := harness.collectionRevision
	wantError := error(nil)
	wantChanged := false
	if add {
		if document.lifecycle == "trashed" {
			wantError = store.ErrLifecycleConflict
		} else if !document.member {
			wantChanged = true
		}
	} else if document.member {
		wantChanged = true
	}
	var result store.Collection
	var changed bool
	var err error
	if add {
		result, changed, err = harness.workbench.AddDocumentToCollectionExpected(t.Context(), harness.collectionID, document.upload.DocumentID, beforeRevision)
	} else {
		result, changed, err = harness.workbench.RemoveDocumentFromCollectionExpected(t.Context(), harness.collectionID, document.upload.DocumentID, beforeRevision)
	}
	if wantError != nil {
		if !errors.Is(err, wantError) || changed {
			sequenceFatal(t, step, "membership add=%t = %#v, changed=%t, err=%v", add, result, changed, err)
		}
		harness.cover(sequenceOutcomeMembershipTrashConflict)
		return
	}
	if err != nil || changed != wantChanged || result.ID != harness.collectionID {
		sequenceFatal(t, step, "membership add=%t = %#v, changed=%t, err=%v", add, result, changed, err)
	}
	if wantChanged {
		if result.Revision <= beforeRevision {
			sequenceFatal(t, step, "membership revision = %d, want > %d", result.Revision, beforeRevision)
		}
		harness.collectionRevision = result.Revision
		document.member = add
		if add {
			harness.cover(sequenceOutcomeMembershipAdded)
		} else {
			harness.cover(sequenceOutcomeMembershipRemoved)
		}
	} else if result.Revision != beforeRevision {
		sequenceFatal(t, step, "idempotent membership revision = %d, want %d", result.Revision, beforeRevision)
	} else if add {
		harness.cover(sequenceOutcomeMembershipAddUnchanged)
	} else {
		harness.cover(sequenceOutcomeMembershipRemoveUnchanged)
	}
}

func (harness *knowledgeSequenceHarness) reopenServices(t *testing.T, step int) {
	t.Helper()
	if err := harness.database.Close(); err != nil {
		sequenceFatal(t, step, "close database for reopen: %v", err)
	}
	harness.database = nil
	harness.workbench = nil
	harness.lifecycle = nil
	harness.open(t)
	harness.cover(sequenceOutcomeReopened)
}

func (harness *knowledgeSequenceHarness) sweep(t *testing.T, step int) {
	t.Helper()
	wantProcessed := 0
	if harness.blobCandidate {
		wantProcessed = 1
	}
	result, err := harness.lifecycle.Sweep(t.Context(), knowledgeSequenceLimit)
	if err != nil || result.ProcessedCandidates != wantProcessed || len(result.PendingBlobIDs) != 0 {
		sequenceFatal(t, step, "reference-aware sweep = %#v, err=%v", result, err)
	}
	if harness.blobCandidate {
		if harness.blobReferences < 1 || len(result.DeletedBlobIDs) != 0 ||
			len(result.RetainedSharedIDs) != 1 || result.RetainedSharedIDs[0] != harness.sharedBlobID {
			sequenceFatal(t, step, "reference-aware sweep result = %#v, references=%d", result, harness.blobReferences)
		}
		harness.blobCandidate = false
		harness.cover(sequenceOutcomeSweepRetained)
	} else if len(result.DeletedBlobIDs) != 0 || len(result.RetainedSharedIDs) != 0 {
		sequenceFatal(t, step, "empty sweep result = %#v", result)
	} else {
		harness.cover(sequenceOutcomeSweepEmpty)
	}
}
