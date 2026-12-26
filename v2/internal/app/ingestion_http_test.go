package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
	"github.com/mt-hub8/MindWeaver/v2/platform/config"
)

func TestFailedIngestionProjectionAndExplicitRetrySurviveRestartHTTP(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "mindweaver.v1.json")
	options := Options{
		ConfigPath: configPath, FirstRunVaultRoot: "./vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	}
	application := startTestApp(t, options)
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	upload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", bytes.NewReader([]byte{0xff, 0xfe, 0xfd}))
	upload.Header.Set("Content-Type", "application/octet-stream")
	upload.Header.Set("Idempotency-Key", "invalid-text-retry-e2e")
	setUploadMetadata(upload, "Invalid text", "invalid.txt")
	result := do(t, client, upload)
	if result.StatusCode != http.StatusAccepted {
		t.Fatalf("invalid text upload status/body = %d %q", result.StatusCode, result.body)
	}
	var accepted struct {
		DocumentID string `json:"documentId"`
		JobID      string `json:"jobId"`
	}
	if err := json.Unmarshal(result.body, &accepted); err != nil || accepted.DocumentID == "" || accepted.JobID == "" {
		t.Fatalf("invalid text accepted = %#v, %v", accepted, err)
	}
	failed := waitForTerminalJob(t, client, application, session, accepted.JobID)
	if failed.Status != "failed" || failed.ErrorCode != "SOURCE_INVALID_TEXT" || failed.Attempt != 1 {
		t.Fatalf("failed ingestion = %#v", failed)
	}
	document := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), accepted.DocumentID)
	if document.IngestionJobID != accepted.JobID || document.IngestionStatus != "failed" ||
		document.IngestionErrorCode != "SOURCE_INVALID_TEXT" || document.IngestionAttempt != 1 || document.IngestionMaxAttempts < 1 {
		t.Fatalf("failed document projection = %#v", document)
	}

	shutdownTestApp(t, application)
	application = startTestApp(t, Options{
		ConfigPath: configPath, FirstRunVaultRoot: "ignored",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	})
	session = exchangeApp(t, client, application)
	reopened := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), accepted.DocumentID)
	if reopened.IngestionJobID != accepted.JobID || reopened.IngestionStatus != "failed" || reopened.IngestionErrorCode != "SOURCE_INVALID_TEXT" || reopened.Revision != document.Revision {
		t.Fatalf("reopened failed document projection = %#v, before=%#v", reopened, document)
	}
	retryRequest := appJSONRequest(t, application, session, "/api/v1/documents/retry-ingestion",
		fmt.Sprintf(`{"documentId":%q,"expectedRevision":%d}`, reopened.ID, reopened.Revision))
	retryResult := do(t, client, retryRequest)
	var retry struct {
		Document documentView `json:"document"`
		Changed  bool         `json:"changed"`
	}
	if retryResult.StatusCode != http.StatusOK || json.Unmarshal(retryResult.body, &retry) != nil || !retry.Changed {
		t.Fatalf("retry ingestion status/body = %d %q", retryResult.StatusCode, retryResult.body)
	}
	if retry.Document.IngestionJobID != accepted.JobID || retry.Document.IngestionStatus != "queued" ||
		retry.Document.IngestionErrorCode != "" || retry.Document.IngestionAttempt != 0 || retry.Document.Revision <= reopened.Revision {
		t.Fatalf("retried document projection = %#v", retry.Document)
	}
	failedAgain := waitForTerminalJob(t, client, application, session, accepted.JobID)
	if failedAgain.Status != "failed" || failedAgain.ErrorCode != "SOURCE_INVALID_TEXT" || failedAgain.Attempt != 1 {
		t.Fatalf("retried terminal ingestion = %#v", failedAgain)
	}
	refreshed := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), accepted.DocumentID)
	if refreshed.IngestionStatus != "failed" || refreshed.IngestionErrorCode != "SOURCE_INVALID_TEXT" || refreshed.IngestionAttempt != 1 {
		t.Fatalf("refreshed retry failure projection = %#v", refreshed)
	}
}

func TestCancelledIngestionProjectionRetryAndSucceededConflictHTTP(t *testing.T) {
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "vault")
	configPath := filepath.Join(root, "mindweaver.v1.json")
	if err := config.WriteNew(t.Context(), configPath, config.Default(vaultRoot)); err != nil {
		t.Fatal(err)
	}
	opened, err := vault.Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	paths := opened.Paths()
	database, err := store.Open(t.Context(), filepath.Join(paths.Data, store.DatabaseFileName), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.OpenStore(paths.Blobs)
	if err != nil {
		t.Fatal(err)
	}
	service, err := workbench.New(database, blobs)
	if err != nil {
		t.Fatal(err)
	}
	upload, err := service.Upload(t.Context(), workbench.UploadRequest{
		IdempotencyKey: "cancelled-retry-e2e", Title: "Cancelled retry",
		Filename: "cancelled.txt", Source: strings.NewReader("cancelled ingestion can be retried after restart"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Cancel(t.Context(), upload.JobID); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	application := startTestApp(t, Options{
		ConfigPath: configPath, WorkerInterval: 10 * time.Millisecond,
		PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	cancelled := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), upload.DocumentID)
	if cancelled.IngestionJobID != upload.JobID || cancelled.IngestionStatus != "cancelled" || cancelled.IngestionAttempt != 0 || cancelled.IngestionErrorCode != "" {
		t.Fatalf("cancelled restart projection = %#v", cancelled)
	}
	retryRequest := appJSONRequest(t, application, session, "/api/v1/documents/retry-ingestion",
		fmt.Sprintf(`{"documentId":%q,"expectedRevision":%d}`, cancelled.ID, cancelled.Revision))
	retryResult := do(t, client, retryRequest)
	if retryResult.StatusCode != http.StatusOK || !bytes.Contains(retryResult.body, []byte(`"changed":true`)) || !bytes.Contains(retryResult.body, []byte(upload.JobID)) {
		t.Fatalf("cancelled retry status/body = %d %q", retryResult.StatusCode, retryResult.body)
	}
	finished := waitForJob(t, client, application, session, upload.JobID, "succeeded")
	if finished.Attempt != 1 {
		t.Fatalf("retried cancelled job = %#v", finished)
	}
	succeeded := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), upload.DocumentID)
	if succeeded.IngestionStatus != "succeeded" || succeeded.IngestionJobID != upload.JobID || succeeded.ActiveRevisionID == "" {
		t.Fatalf("succeeded retry projection = %#v", succeeded)
	}
	conflictRequest := appJSONRequest(t, application, session, "/api/v1/documents/retry-ingestion",
		fmt.Sprintf(`{"documentId":%q,"expectedRevision":%d}`, succeeded.ID, succeeded.Revision))
	conflict := do(t, client, conflictRequest)
	if conflict.StatusCode != http.StatusConflict || !bytes.Contains(conflict.body, []byte(`"code":"CONFLICT"`)) {
		t.Fatalf("succeeded retry conflict status/body = %d %q", conflict.StatusCode, conflict.body)
	}
}

func TestHTTPCancelInterruptsActiveIngestionAndWorkerContinuesAcrossReopen(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "configuration", "mindweaver.v1.json")
	ready := filepath.Join(root, "pdf-helper-ready")
	t.Setenv(appPDFCancelHelperReadyEnvironment, ready)
	options := Options{
		ConfigPath: configPath, FirstRunVaultRoot: "../vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: appPDFCancelHelperExecutable(t),
	}
	application := startTestApp(t, options)
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)

	upload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload",
		strings.NewReader("%PDF-1.7\nreal helper cancellation boundary"))
	upload.Header.Set("Content-Type", "application/octet-stream")
	upload.Header.Set("Idempotency-Key", "active-pdf-cancel-e2e")
	setUploadMetadata(upload, "Active PDF cancellation", "active-cancel.pdf")
	uploadResult := do(t, client, upload)
	var cancelledUpload struct {
		DocumentID string `json:"documentId"`
		JobID      string `json:"jobId"`
		Created    bool   `json:"created"`
	}
	if uploadResult.StatusCode != http.StatusAccepted || json.Unmarshal(uploadResult.body, &cancelledUpload) != nil ||
		cancelledUpload.DocumentID == "" || cancelledUpload.JobID == "" || !cancelledUpload.Created {
		t.Fatalf("PDF upload status/body = %d %q, decoded = %#v", uploadResult.StatusCode, uploadResult.body, cancelledUpload)
	}
	waitForFile(t, ready)

	cancelResult := do(t, client, appJSONRequest(t, application, session, "/api/v1/jobs/cancel",
		fmt.Sprintf(`{"id":%q}`, cancelledUpload.JobID)))
	if cancelResult.StatusCode != http.StatusNoContent || len(cancelResult.body) != 0 {
		t.Fatalf("cancel status/body = %d %q", cancelResult.StatusCode, cancelResult.body)
	}
	cancelledJob := waitForJob(t, client, application, session, cancelledUpload.JobID, "cancelled")
	if cancelledJob.Attempt != 1 || !cancelledJob.CancelRequested || cancelledJob.ErrorCode != "" {
		t.Fatalf("cancelled job = %#v", cancelledJob)
	}
	cancelledDocument := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), cancelledUpload.DocumentID)
	if cancelledDocument.IngestionStatus != "cancelled" || cancelledDocument.IngestionAttempt != 1 ||
		cancelledDocument.IngestionErrorCode != "" || cancelledDocument.ActiveRevisionID != "" {
		t.Fatalf("cancelled document projection = %#v", cancelledDocument)
	}

	// A user cancellation ends only the matching operation. The same worker
	// must remain live and claim the next queued ingestion normally.
	nextUpload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload",
		strings.NewReader("the ingestion worker continues after one active cancellation"))
	nextUpload.Header.Set("Content-Type", "application/octet-stream")
	nextUpload.Header.Set("Idempotency-Key", "after-active-cancel-e2e")
	setUploadMetadata(nextUpload, "After cancellation", "after-cancel.txt")
	nextResult := do(t, client, nextUpload)
	var succeededUpload struct {
		DocumentID string `json:"documentId"`
		JobID      string `json:"jobId"`
		Created    bool   `json:"created"`
	}
	if nextResult.StatusCode != http.StatusAccepted || json.Unmarshal(nextResult.body, &succeededUpload) != nil ||
		succeededUpload.DocumentID == "" || succeededUpload.JobID == "" || !succeededUpload.Created {
		t.Fatalf("next upload status/body = %d %q, decoded = %#v", nextResult.StatusCode, nextResult.body, succeededUpload)
	}
	if succeeded := waitForJob(t, client, application, session, succeededUpload.JobID, "succeeded"); succeeded.Attempt != 1 {
		t.Fatalf("next job = %#v", succeeded)
	}
	succeededDocument := requireDocumentView(t, listAllDocumentsHTTP(t, client, application, session, 10), succeededUpload.DocumentID)
	if succeededDocument.IngestionStatus != "succeeded" || succeededDocument.ActiveRevisionID == "" {
		t.Fatalf("next document projection = %#v", succeededDocument)
	}

	shutdownTestApp(t, application)
	application = startTestApp(t, options)
	session = exchangeApp(t, client, application)
	reopenedCancelled := waitForJob(t, client, application, session, cancelledUpload.JobID, "cancelled")
	reopenedSucceeded := waitForJob(t, client, application, session, succeededUpload.JobID, "succeeded")
	if reopenedCancelled.Attempt != 1 || !reopenedCancelled.CancelRequested || reopenedSucceeded.Attempt != 1 {
		t.Fatalf("reopened jobs: cancelled=%#v succeeded=%#v", reopenedCancelled, reopenedSucceeded)
	}
	reopenedDocuments := listAllDocumentsHTTP(t, client, application, session, 10)
	reopenedCancelledDocument := requireDocumentView(t, reopenedDocuments, cancelledUpload.DocumentID)
	reopenedSucceededDocument := requireDocumentView(t, reopenedDocuments, succeededUpload.DocumentID)
	if reopenedCancelledDocument.IngestionStatus != "cancelled" || reopenedCancelledDocument.ActiveRevisionID != "" ||
		reopenedSucceededDocument.IngestionStatus != "succeeded" || reopenedSucceededDocument.ActiveRevisionID == "" {
		t.Fatalf("reopened projections: cancelled=%#v succeeded=%#v", reopenedCancelledDocument, reopenedSucceededDocument)
	}
}
