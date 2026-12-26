package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
)

type httpResult struct {
	StatusCode int
	Header     http.Header
	body       []byte
}

func startTestApp(t *testing.T, options Options) *App {
	t.Helper()
	application, err := Start(context.Background(), options)
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = application.Shutdown(ctx)
	})
	return application
}

func shutdownTestApp(t *testing.T, application *App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := application.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
}

func newHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func exchangeApp(t *testing.T, client *http.Client, application *App) testSession {
	t.Helper()
	launch, err := url.Parse(application.LaunchURL())
	if err != nil {
		t.Fatal(err)
	}
	params, err := url.ParseQuery(launch.Fragment)
	if err != nil || params.Get("bootstrap") == "" {
		t.Fatalf("launch fragment = %q, err=%v", launch.Fragment, err)
	}
	request, err := http.NewRequest(http.MethodPost, application.Origin()+localhttp.BootstrapExchangePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", application.Origin())
	request.Header.Set(localhttp.BootstrapHeader, params.Get("bootstrap"))
	result := do(t, client, request)
	if result.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap status/body = %d %q", result.StatusCode, result.body)
	}
	var payload struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(result.body, &payload); err != nil || payload.CSRFToken == "" {
		t.Fatalf("bootstrap payload = %#v, err=%v", payload, err)
	}
	cookies := result.Header.Values("Set-Cookie")
	if len(cookies) != 1 {
		t.Fatalf("Set-Cookie count = %d", len(cookies))
	}
	response := &http.Response{Header: result.Header}
	parsed := response.Cookies()
	if len(parsed) != 1 {
		t.Fatalf("parsed cookie count = %d", len(parsed))
	}
	return testSession{cookie: parsed[0], csrf: payload.CSRFToken}
}

func assertEmbeddedShell(t *testing.T, client *http.Client, application *App) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, application.Origin()+"/", nil)
	request.Header.Set("Sec-Fetch-Site", "none")
	request.Header.Set("Sec-Fetch-Mode", "navigate")
	request.Header.Set("Sec-Fetch-Dest", "document")
	result := do(t, client, request)
	if result.StatusCode != http.StatusOK || !bytes.Contains(result.body, []byte("MindWeaver")) || bytes.Contains(result.body, []byte("#bootstrap=")) {
		t.Fatalf("shell status/body = %d %q", result.StatusCode, result.body)
	}
	assetPattern := regexp.MustCompile(`(?:href|src)="(/assets/app-[0-9a-f]+\.(?:css|js))"`)
	matches := assetPattern.FindAllSubmatch(result.body, -1)
	if len(matches) != 2 {
		t.Fatalf("asset references = %q", matches)
	}
	for _, match := range matches {
		asset, _ := http.NewRequest(http.MethodGet, application.Origin()+string(match[1]), nil)
		asset.Header.Set("Sec-Fetch-Site", "same-origin")
		asset.Header.Set("Sec-Fetch-Mode", "no-cors")
		if strings.HasSuffix(string(match[1]), ".js") {
			asset.Header.Set("Sec-Fetch-Dest", "script")
		} else {
			asset.Header.Set("Sec-Fetch-Dest", "style")
		}
		assetResult := do(t, client, asset)
		if assetResult.StatusCode != http.StatusOK {
			t.Fatalf("asset %s status/body = %d %q", match[1], assetResult.StatusCode, assetResult.body)
		}
	}
}

func appRequest(t *testing.T, application *App, session testSession, method, path string, body io.Reader) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, application.Origin()+path, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", application.Origin())
	request.AddCookie(session.cookie)
	if method != http.MethodGet && method != http.MethodHead {
		request.Header.Set(localhttp.CSRFHeader, session.csrf)
	}
	return request
}

func appJSONRequest(t *testing.T, application *App, session testSession, path, body string) *http.Request {
	t.Helper()
	request := appRequest(t, application, session, http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func setUploadMetadata(request *http.Request, title, filename string) {
	request.Header.Set("X-MindWeaver-Title-B64", base64.RawURLEncoding.EncodeToString([]byte(title)))
	request.Header.Set("X-MindWeaver-Filename-B64", base64.RawURLEncoding.EncodeToString([]byte(filename)))
}

func searchAPI(t *testing.T, client *http.Client, application *App, session testSession, query, collection string) httpResult {
	t.Helper()
	values := url.Values{"q": {query}, "limit": {"20"}}
	if collection != "" {
		values.Set("collection_id", collection)
	}
	return do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/search?"+values.Encode(), nil))
}

func listAllDocumentsHTTP(t *testing.T, client *http.Client, application *App, session testSession, limit int) []documentView {
	t.Helper()
	var documents []documentView
	cursor := ""
	seenCursors := make(map[string]struct{})
	for pageNumber := 0; pageNumber < 1000; pageNumber++ {
		values := url.Values{"limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			values.Set("cursor", cursor)
		}
		result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/documents?"+values.Encode(), nil))
		if result.StatusCode != http.StatusOK {
			t.Fatalf("document page %d status/body = %d %q", pageNumber, result.StatusCode, result.body)
		}
		var payload struct {
			Documents  []documentView `json:"documents"`
			NextCursor string         `json:"nextCursor"`
		}
		if err := json.Unmarshal(result.body, &payload); err != nil {
			t.Fatal(err)
		}
		documents = append(documents, payload.Documents...)
		if payload.NextCursor == "" {
			return documents
		}
		if _, repeated := seenCursors[payload.NextCursor]; repeated {
			t.Fatalf("document cursor repeated: %q", payload.NextCursor)
		}
		seenCursors[payload.NextCursor] = struct{}{}
		cursor = payload.NextCursor
	}
	t.Fatal("document catalog did not terminate")
	return nil
}

func listAllCollectionsHTTP(t *testing.T, client *http.Client, application *App, session testSession, limit int) []collectionView {
	t.Helper()
	var collections []collectionView
	cursor := ""
	for pageNumber := 0; pageNumber < 1000; pageNumber++ {
		values := url.Values{"limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			values.Set("cursor", cursor)
		}
		result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/collections?"+values.Encode(), nil))
		if result.StatusCode != http.StatusOK {
			t.Fatalf("collection page %d status/body = %d %q", pageNumber, result.StatusCode, result.body)
		}
		var payload struct {
			Collections []collectionView `json:"collections"`
			NextCursor  string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(result.body, &payload); err != nil {
			t.Fatal(err)
		}
		collections = append(collections, payload.Collections...)
		if payload.NextCursor == "" {
			return collections
		}
		cursor = payload.NextCursor
	}
	t.Fatal("collection catalog did not terminate")
	return nil
}

func listAllMembersHTTP(t *testing.T, client *http.Client, application *App, session testSession, collectionID string, limit int) []documentView {
	t.Helper()
	var documents []documentView
	cursor := ""
	for pageNumber := 0; pageNumber < 1000; pageNumber++ {
		values := url.Values{"collection_id": {collectionID}, "limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			values.Set("cursor", cursor)
		}
		result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/collections/members?"+values.Encode(), nil))
		if result.StatusCode != http.StatusOK {
			t.Fatalf("member page %d status/body = %d %q", pageNumber, result.StatusCode, result.body)
		}
		var payload struct {
			Members []struct {
				Document documentView `json:"document"`
			} `json:"members"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(result.body, &payload); err != nil {
			t.Fatal(err)
		}
		for _, member := range payload.Members {
			documents = append(documents, member.Document)
		}
		if payload.NextCursor == "" {
			return documents
		}
		cursor = payload.NextCursor
	}
	t.Fatal("member catalog did not terminate")
	return nil
}

func mutateMembershipHTTP(
	t *testing.T,
	client *http.Client,
	application *App,
	session testSession,
	method, collectionID, documentID string,
	expectedRevision int64,
	wantStatus int,
) (collectionView, bool) {
	t.Helper()
	body, err := json.Marshal(struct {
		CollectionID     string `json:"collectionId"`
		DocumentID       string `json:"documentId"`
		ExpectedRevision int64  `json:"expectedRevision"`
	}{collectionID, documentID, expectedRevision})
	if err != nil {
		t.Fatal(err)
	}
	request := appRequest(t, application, session, method, "/api/v1/collections/members", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	result := do(t, client, request)
	if result.StatusCode != wantStatus {
		t.Fatalf("%s membership status/body = %d %q, want %d", method, result.StatusCode, result.body, wantStatus)
	}
	if wantStatus != http.StatusOK {
		if !bytes.Contains(result.body, []byte(`"code":"CONFLICT"`)) {
			t.Fatalf("membership conflict body = %q", result.body)
		}
		return collectionView{}, false
	}
	var payload struct {
		Collection collectionView `json:"collection"`
		Changed    bool           `json:"changed"`
	}
	if err := json.Unmarshal(result.body, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Collection, payload.Changed
}

func mutateDocumentHTTP(
	t *testing.T,
	client *http.Client,
	application *App,
	session testSession,
	operation, documentID string,
	expectedRevision int64,
	wantStatus int,
) lifecycleView {
	t.Helper()
	body, err := json.Marshal(documentMutationInput{DocumentID: documentID, ExpectedRevision: expectedRevision})
	if err != nil {
		t.Fatal(err)
	}
	request := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/"+operation, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	result := do(t, client, request)
	if result.StatusCode != wantStatus {
		t.Fatalf("%s document status/body = %d %q, want %d", operation, result.StatusCode, result.body, wantStatus)
	}
	if wantStatus != http.StatusOK {
		if !bytes.Contains(result.body, []byte(`"code":"CONFLICT"`)) {
			t.Fatalf("document conflict body = %q", result.body)
		}
		return lifecycleView{}
	}
	var payload struct {
		Document lifecycleView `json:"document"`
	}
	if err := json.Unmarshal(result.body, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Document
}

func requireDocumentView(t *testing.T, documents []documentView, id string) documentView {
	t.Helper()
	for _, document := range documents {
		if document.ID == id {
			return document
		}
	}
	t.Fatalf("document %q not found", id)
	return documentView{}
}

func hasDocument(documents []documentView, id string) bool {
	for _, document := range documents {
		if document.ID == id {
			return true
		}
	}
	return false
}

func waitForJob(t *testing.T, client *http.Client, application *App, session testSession, id, want string) jobView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/jobs?id="+url.QueryEscape(id), nil))
		if result.StatusCode != http.StatusOK {
			t.Fatalf("job status/body = %d %q", result.StatusCode, result.body)
		}
		var payload struct {
			Job jobView `json:"job"`
		}
		if err := json.Unmarshal(result.body, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Job.Status == want {
			return payload.Job
		}
		if payload.Job.Status == "failed" || payload.Job.Status == "cancelled" {
			t.Fatalf("job reached %s: %#v", payload.Job.Status, payload.Job)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach %s", id, want)
	return jobView{}
}

func waitForTerminalJob(t *testing.T, client *http.Client, application *App, session testSession, id string) jobView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/jobs?id="+url.QueryEscape(id), nil))
		if result.StatusCode != http.StatusOK {
			t.Fatalf("job status/body = %d %q", result.StatusCode, result.body)
		}
		var payload struct {
			Job jobView `json:"job"`
		}
		if err := json.Unmarshal(result.body, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Job.Status == "failed" || payload.Job.Status == "cancelled" || payload.Job.Status == "succeeded" {
			return payload.Job
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach a terminal status", id)
	return jobView{}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("test process did not publish its ready marker")
}

func appPDFCancelHelperExecutable(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info, statErr := os.Stat(executable); statErr != nil || !info.Mode().IsRegular() {
		t.Fatalf("test helper executable %q is unavailable or not a regular file: %v", executable, statErr)
	}
	capability := make([]byte, 32)
	if _, err := rand.Read(capability); err != nil {
		t.Fatal(err)
	}
	t.Setenv(appPDFCancelHelperCapabilityEnvironment, hex.EncodeToString(capability))
	return executable
}

func do(t *testing.T, client *http.Client, request *http.Request) httpResult {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return httpResult{StatusCode: response.StatusCode, Header: response.Header.Clone(), body: body}
}
