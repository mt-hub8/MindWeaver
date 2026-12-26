package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	"github.com/mt-hub8/MindWeaver/v2/internal/lifecycle"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	"github.com/mt-hub8/MindWeaver/v2/internal/pdfextract/protocol"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
	"github.com/mt-hub8/MindWeaver/v2/platform/config"
)

const (
	appPDFCancelHelperCapabilityEnvironment = "MW_APP_PDF_CANCEL_HELPER_CAPABILITY"
	appPDFCancelHelperReadyEnvironment      = "MW_APP_PDF_CANCEL_READY"
)

func TestMain(m *testing.M) {
	capability, err := hex.DecodeString(os.Getenv(appPDFCancelHelperCapabilityEnvironment))
	if err == nil && len(capability) == 32 {
		runAppPDFCancelHelperProcess()
	}
	os.Exit(m.Run())
}

func runAppPDFCancelHelperProcess() {
	if len(os.Args) == 2 && os.Args[1] == protocol.ProbeArgument {
		if err := protocol.WriteProbe(os.Stdout); err != nil {
			os.Exit(74)
		}
		os.Exit(0)
	}
	if len(os.Args) != 3 || os.Args[1] != "-input" || strings.TrimSpace(os.Args[2]) == "" {
		os.Exit(64)
	}
	ready := os.Getenv(appPDFCancelHelperReadyEnvironment)
	if ready == "" {
		os.Exit(64)
	}
	if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
		os.Exit(74)
	}
	for {
		time.Sleep(time.Hour)
	}
}

type testSession struct {
	cookie *http.Cookie
	csrf   string
}

func TestFirstRunBrowserUploadSearchCollectionAndRestart(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "configuration", "mindweaver.v1.json")
	application := startTestApp(t, Options{
		ConfigPath: configPath, FirstRunVaultRoot: "../vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	})
	if !application.Startup().ConfigCreated {
		t.Fatal("first start did not report configuration creation")
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("configuration not created: %v", err)
	}

	client := newHTTPClient(t)
	assertEmbeddedShell(t, client, application)
	session := exchangeApp(t, client, application)

	runtimeResponse := appRequest(t, application, session, http.MethodGet, "/api/v1/runtime", nil)
	runtimeResponse.Header.Del("Origin")
	runtimeResponse.Header.Set("Sec-Fetch-Site", "same-origin")
	runtimeResponse.Header.Set("Sec-Fetch-Mode", "cors")
	runtimeResponse.Header.Set("Sec-Fetch-Dest", "empty")
	runtimeResult := do(t, client, runtimeResponse)
	if runtimeResult.StatusCode != http.StatusOK || !bytes.Contains(runtimeResult.body, []byte(`"modelStatus":"unconfigured"`)) || !bytes.Contains(runtimeResult.body, []byte(`"pdfAvailable":false`)) {
		t.Fatalf("runtime status/body = %d %q", runtimeResult.StatusCode, runtimeResult.body)
	}
	pdfUpload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", strings.NewReader("%PDF-1.4"))
	pdfUpload.Header.Set("Content-Type", "application/octet-stream")
	pdfUpload.Header.Set("Idempotency-Key", "upload-pdf-unavailable")
	setUploadMetadata(pdfUpload, "PDF 测试", "test.pdf")
	pdfResult := do(t, client, pdfUpload)
	if pdfResult.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(pdfResult.body, []byte("PDF")) {
		t.Fatalf("unavailable PDF status/body = %d %q", pdfResult.StatusCode, pdfResult.body)
	}

	upload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", strings.NewReader("离线知识工作台支持中文全文检索。\n重启后仍然可以查询。"))
	upload.Header.Set("Content-Type", "application/octet-stream")
	upload.Header.Set("Idempotency-Key", "upload-e2e-1")
	setUploadMetadata(upload, "本地工作台说明", "knowledge.md")
	uploadResult := do(t, client, upload)
	if uploadResult.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status/body = %d %q", uploadResult.StatusCode, uploadResult.body)
	}
	var accepted struct {
		DocumentID string `json:"documentId"`
		JobID      string `json:"jobId"`
		Created    bool   `json:"created"`
	}
	if err := json.Unmarshal(uploadResult.body, &accepted); err != nil || accepted.DocumentID == "" || accepted.JobID == "" || !accepted.Created {
		t.Fatalf("accepted upload = %#v, err=%v", accepted, err)
	}

	job := waitForJob(t, client, application, session, accepted.JobID, "succeeded")
	if job.ErrorCode != "" || job.Attempt != 1 {
		t.Fatalf("finished job = %#v", job)
	}

	searchResult := searchAPI(t, client, application, session, "中文全文检索", "")
	if searchResult.StatusCode != http.StatusOK || !bytes.Contains(searchResult.body, []byte(accepted.DocumentID)) {
		t.Fatalf("search status/body = %d %q", searchResult.StatusCode, searchResult.body)
	}

	collectionRequest := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"产品资料"}`)
	collectionRequest.Header.Set("Idempotency-Key", "collection-e2e-1")
	collectionResult := do(t, client, collectionRequest)
	if collectionResult.StatusCode != http.StatusCreated {
		t.Fatalf("collection status/body = %d %q", collectionResult.StatusCode, collectionResult.body)
	}
	var collectionPayload struct {
		Collection struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		} `json:"collection"`
	}
	if err := json.Unmarshal(collectionResult.body, &collectionPayload); err != nil || collectionPayload.Collection.ID == "" {
		t.Fatalf("collection payload = %#v, err=%v", collectionPayload, err)
	}
	membership := appJSONRequest(t, application, session, "/api/v1/collections/members",
		`{"collectionId":"`+collectionPayload.Collection.ID+`","documentId":"`+accepted.DocumentID+`","expectedRevision":`+strconv.FormatInt(collectionPayload.Collection.Revision, 10)+`}`)
	membershipResult := do(t, client, membership)
	if membershipResult.StatusCode != http.StatusOK {
		t.Fatalf("membership status/body = %d %q", membershipResult.StatusCode, membershipResult.body)
	}
	if scoped := searchAPI(t, client, application, session, "中文全文检索", collectionPayload.Collection.ID); scoped.StatusCode != http.StatusOK || !bytes.Contains(scoped.body, []byte(accepted.DocumentID)) {
		t.Fatalf("scoped search status/body = %d %q", scoped.StatusCode, scoped.body)
	}
	if empty := searchAPI(t, client, application, session, "中文全文检索", "missing-collection"); empty.StatusCode != http.StatusOK || !bytes.Contains(empty.body, []byte(`"hits":[]`)) {
		t.Fatalf("empty scope status/body = %d %q", empty.StatusCode, empty.body)
	}

	// The same key and bytes converge on the original durable identities.
	replay := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", strings.NewReader("离线知识工作台支持中文全文检索。\n重启后仍然可以查询。"))
	replay.Header.Set("Content-Type", "application/octet-stream")
	replay.Header.Set("Idempotency-Key", "upload-e2e-1")
	setUploadMetadata(replay, "本地工作台说明", "knowledge.md")
	replayResult := do(t, client, replay)
	if replayResult.StatusCode != http.StatusOK || !bytes.Contains(replayResult.body, []byte(`"created":false`)) || !bytes.Contains(replayResult.body, []byte(accepted.JobID)) {
		t.Fatalf("replay status/body = %d %q", replayResult.StatusCode, replayResult.body)
	}

	shutdownTestApp(t, application)
	application = startTestApp(t, Options{ConfigPath: configPath, FirstRunVaultRoot: "ignored", WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper")})
	if application.Startup().ConfigCreated {
		t.Fatal("restart incorrectly reported configuration creation")
	}
	session = exchangeApp(t, client, application)
	searchResult = searchAPI(t, client, application, session, "中文全文检索", "")
	if searchResult.StatusCode != http.StatusOK || !bytes.Contains(searchResult.body, []byte(accepted.DocumentID)) {
		t.Fatalf("restart search status/body = %d %q", searchResult.StatusCode, searchResult.body)
	}
}

func TestStartupReconcilesBeforeListeningAndStrictJSONProblem(t *testing.T) {
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "vault")
	configPath := filepath.Join(root, "mindweaver.v1.json")
	if err := config.WriteNew(context.Background(), configPath, config.Default(vaultRoot)); err != nil {
		t.Fatal(err)
	}
	opened, err := vault.Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	paths := opened.Paths()
	staging := filepath.Join(paths.Blobs, "staging")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(staging, "import-abandoned")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(context.Background(), filepath.Join(paths.Data, store.DatabaseFileName), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.OpenStore(paths.Blobs)
	if err != nil {
		t.Fatal(err)
	}
	objectPath, objectContent := prepareFailedPurge(t, database, blobs, paths.Blobs, "startup-sweep")
	if err := os.Remove(objectPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objectPath, objectContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := database.Enqueue(context.Background(), store.EnqueueParams{ID: "expired-job", Kind: "TEST_ONLY", MaxAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Claim(context.Background(), store.ClaimParams{Owner: "crashed-worker", LeaseDuration: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	observedCleanupBeforeRoutes := false
	application := startTestApp(t, Options{
		ConfigPath: configPath, WorkerInterval: 10 * time.Millisecond,
		ExtraRoutes: []RouteRegistrar{func(*localhttp.Router) error {
			observedCleanupBeforeRoutes = true
			if _, err := os.Lstat(objectPath); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("pending blob still reachable while registering routes: %w", err)
			}
			return nil
		}},
	})
	if !observedCleanupBeforeRoutes {
		t.Fatal("extra route registrar did not observe startup ordering")
	}
	if application.Startup().RecoveredJobs != 1 || application.Startup().CleanedStagingFiles != 1 || application.Startup().SweptBlobCandidates != 1 {
		t.Fatalf("startup evidence = %#v", application.Startup())
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging file still exists: %v", err)
	}

	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	duplicate := appJSONRequest(t, application, session, "/api/v1/jobs/cancel", `{"id":"expired-job","id":"other"}`)
	result := do(t, client, duplicate)
	if result.StatusCode != http.StatusBadRequest || result.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("duplicate JSON status/headers/body = %d %v %q", result.StatusCode, result.Header, result.body)
	}
	var problem transport.Problem
	if err := json.Unmarshal(result.body, &problem); err != nil || problem.Code != transport.CodeInvalidArgument || problem.RequestID == "" {
		t.Fatalf("problem = %#v, err=%v", problem, err)
	}
}

func TestStartupFailsClosedWhenPendingBlobCleanupFails(t *testing.T) {
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "vault")
	configPath := filepath.Join(root, "mindweaver.v1.json")
	if err := config.WriteNew(context.Background(), configPath, config.Default(vaultRoot)); err != nil {
		t.Fatal(err)
	}
	opened, err := vault.Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	paths := opened.Paths()
	database, err := store.Open(context.Background(), filepath.Join(paths.Data, store.DatabaseFileName), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.OpenStore(paths.Blobs)
	if err != nil {
		t.Fatal(err)
	}
	objectPath, _ := prepareFailedPurge(t, database, blobs, paths.Blobs, "startup-fail-closed")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	routeCalled := false
	application, err := Start(context.Background(), Options{
		ConfigPath: configPath, WorkerInterval: 10 * time.Millisecond,
		ExtraRoutes: []RouteRegistrar{func(*localhttp.Router) error {
			routeCalled = true
			return nil
		}},
	})
	if application != nil || err == nil || !strings.Contains(err.Error(), "reconcile pending blob deletion") {
		if application != nil {
			shutdownTestApp(t, application)
		}
		t.Fatalf("Start() with failed cleanup = %#v, %v", application, err)
	}
	if routeCalled {
		t.Fatal("route registration became reachable after startup cleanup failed")
	}
	if info, statErr := os.Lstat(objectPath); statErr != nil || !info.IsDir() {
		t.Fatalf("failed cleanup target changed = %#v, %v", info, statErr)
	}
	reopened, reopenErr := vault.Open(vaultRoot)
	if reopenErr != nil {
		t.Fatalf("failed Start retained Vault ownership: %v", reopenErr)
	}
	if closeErr := reopened.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestStartupRequiresSuccessfulPDFHelperProbe(t *testing.T) {
	root := t.TempDir()
	badHelper := filepath.Join(root, "ordinary-file-not-a-pdf-helper")
	if runtime.GOOS == "windows" {
		badHelper += ".exe"
	}
	if err := os.WriteFile(badHelper, []byte("this is not an executable helper"), 0o700); err != nil {
		t.Fatal(err)
	}
	application := startTestApp(t, Options{
		ConfigPath: filepath.Join(root, "mindweaver.v1.json"), FirstRunVaultRoot: "./vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: badHelper,
	})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/runtime", nil))
	if result.StatusCode != http.StatusOK || !bytes.Contains(result.body, []byte(`"pdfAvailable":false`)) {
		t.Fatalf("runtime status/body for invalid helper = %d %q", result.StatusCode, result.body)
	}
}

type scriptedLifecycleSweeper struct {
	results []lifecycle.SweepResult
	errors  []error
	calls   int
}

func (s *scriptedLifecycleSweeper) Sweep(context.Context, int) (lifecycle.SweepResult, error) {
	index := s.calls
	s.calls++
	if index >= len(s.results) {
		return lifecycle.SweepResult{}, errors.New("unexpected extra sweep")
	}
	var err error
	if index < len(s.errors) {
		err = s.errors[index]
	}
	return s.results[index], err
}

func TestStartupLifecycleSweepDrainsBatchesAndFailsOnPendingWork(t *testing.T) {
	drained := &scriptedLifecycleSweeper{results: []lifecycle.SweepResult{
		{ProcessedCandidates: startupSweepBatch},
		{ProcessedCandidates: 7},
		{},
	}}
	processed, err := sweepLifecycleAtStartup(t.Context(), drained)
	if err != nil || processed != startupSweepBatch+7 || drained.calls != 3 {
		t.Fatalf("drained startup sweep = %d, calls=%d, err=%v", processed, drained.calls, err)
	}
	pending := &scriptedLifecycleSweeper{results: []lifecycle.SweepResult{{
		ProcessedCandidates: 1, PendingBlobIDs: []string{"sha256:pending"},
	}}}
	if processed, err := sweepLifecycleAtStartup(t.Context(), pending); err == nil || processed != 1 || pending.calls != 1 {
		t.Fatalf("pending startup sweep = %d, calls=%d, err=%v", processed, pending.calls, err)
	}
}

func prepareFailedPurge(t *testing.T, database *store.Store, blobs *blob.Store, blobsRoot, suffix string) (string, []byte) {
	t.Helper()
	service, err := workbench.New(database, blobs)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("startup durable cleanup " + suffix)
	upload, err := service.Upload(t.Context(), workbench.UploadRequest{
		IdempotencyKey: "cleanup-" + suffix,
		Title:          "Cleanup " + suffix,
		Filename:       "cleanup-" + suffix + ".txt",
		Source:         bytes.NewReader(content),
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err := service.RunOne(t.Context(), "cleanup-fixture-worker", time.Minute)
	if err != nil || job.ID != upload.JobID || job.Status != store.JobSucceeded {
		t.Fatalf("prepare cleanup ingestion = %#v, %v", job, err)
	}
	lifecycleService, err := lifecycle.New(database, blobs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycleService.Trash(t.Context(), upload.DocumentID); err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimPrefix(upload.BlobID, "sha256:")
	objectPath := filepath.Join(blobsRoot, "objects", "sha256", digest[:2], digest[2:])
	if err := os.Remove(objectPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(objectPath, 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := lifecycleService.Purge(t.Context(), upload.DocumentID)
	if err == nil || result.Complete || len(result.PendingBlobIDs) != 1 {
		t.Fatalf("prepare failed purge = %#v, %v", result, err)
	}
	return objectPath, content
}

func TestSecondProcessCannotOpenOwnedVault(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "mindweaver.v1.json")
	first := startTestApp(t, Options{ConfigPath: configPath, FirstRunVaultRoot: "./vault", WorkerInterval: 10 * time.Millisecond})
	second, err := Start(context.Background(), Options{ConfigPath: configPath, WorkerInterval: 10 * time.Millisecond})
	if second != nil || !errors.Is(err, vault.ErrLocked) {
		if second != nil {
			shutdownTestApp(t, second)
		}
		t.Fatalf("second Start() = %#v, %v", second, err)
	}
	shutdownTestApp(t, first)
	third := startTestApp(t, Options{ConfigPath: configPath, WorkerInterval: 10 * time.Millisecond})
	shutdownTestApp(t, third)
}
