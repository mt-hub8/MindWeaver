package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

type blockedAssistantPlanner struct {
	entered chan struct{}
	release <-chan struct{}
}

func (planner blockedAssistantPlanner) Plan(ctx context.Context, _ string) (assistant.GeneratedPlan, error) {
	close(planner.entered)
	<-planner.release
	return assistant.GeneratedPlan{}, ctx.Err()
}

func (blockedAssistantPlanner) CurrentVersion(context.Context) (int64, error) {
	return 1, nil
}

// The provider is simulated; HTTP authentication, configuration, ingestion,
// plan decoding, cache binding, and scoped SQLite search are real.
func TestAssistantPreviewExecuteHTTP(t *testing.T) {
	var modelCalls atomic.Int32
	var modelOutput atomic.Value
	modelOutput.Store(`{"action":"search_collection","searchQuery":"部署方案","message":""}`)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var request struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Stream || request.Model != "test-planner" ||
			len(request.Messages) != 1 || !strings.Contains(request.Messages[0].Content, "searchQuery") {
			t.Error("provider request did not contain the bounded planner prompt")
		}
		modelCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"done": true, "message": map[string]string{"role": "assistant", "content": modelOutput.Load().(string)}})
	}))
	t.Cleanup(provider.Close)
	root := t.TempDir()
	application := startTestApp(t, Options{ConfigPath: filepath.Join(root, "mindweaver.json"), FirstRunVaultRoot: "vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-helper")})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	configResponse := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/assistant/config", nil))
	var configView assistantConfigView
	if configResponse.StatusCode != 200 || json.Unmarshal(configResponse.body, &configView) != nil || configView.Configured ||
		configView.Provider != "ollama" || configView.Model != "" || configView.ProviderConfigVersion != 0 ||
		configView.PromptVersion != assistant.PromptVersion || configView.PromptSHA256 != assistant.PromptSHA256() {
		t.Fatalf("unconfigured fallback identity: %d %s", configResponse.StatusCode, configResponse.body)
	}
	if _, err := application.database.SaveOllamaConfig(t.Context(), store.SaveOllamaConfigParams{
		Endpoint: provider.URL, Model: "test-planner", Timeout: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	configResponse = do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/assistant/config", nil))
	if configResponse.StatusCode != 200 || json.Unmarshal(configResponse.body, &configView) != nil || !configView.Configured ||
		configView.Provider != "ollama" || configView.Model != "test-planner" || configView.ProviderConfigVersion != 1 {
		t.Fatalf("configured fallback identity: %d %s", configResponse.StatusCode, configResponse.body)
	}
	for _, id := range []string{"collection-a", "collection-b"} {
		if _, err := application.database.CreateCollection(t.Context(), id, id); err != nil {
			t.Fatal(err)
		}
	}
	var documentIDs []string
	for _, scope := range []string{"collection-a", "collection-b"} {
		content := strings.Repeat("前", 800) + "部署方案：本机运行。" + strings.Repeat("后", 150)
		upload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", strings.NewReader(content))
		upload.Header.Set("Content-Type", "application/octet-stream")
		upload.Header.Set("Idempotency-Key", scope)
		setUploadMetadata(upload, scope, "notes.md")
		response := do(t, client, upload)
		if response.StatusCode != http.StatusAccepted {
			t.Fatalf("upload: %d %s", response.StatusCode, response.body)
		}
		var accepted struct {
			DocumentID string `json:"documentId"`
			JobID      string `json:"jobId"`
		}
		if err := json.Unmarshal(response.body, &accepted); err != nil {
			t.Fatal(err)
		}
		waitForJob(t, client, application, session, accepted.JobID, "succeeded")
		if err := application.database.AddDocumentToCollection(t.Context(), scope, accepted.DocumentID); err != nil {
			t.Fatal(err)
		}
		documentIDs = append(documentIDs, accepted.DocumentID)
	}
	previewBody := `{"collectionId":"collection-a","requestText":"帮我查找部署方案"}`
	unauthenticated := appJSONRequest(t, application, session, "/api/v1/assistant/preview", previewBody)
	unauthenticated.Header.Del("Cookie")
	if got := do(t, client, unauthenticated); got.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing session: %d", got.StatusCode)
	}
	for _, path := range []string{"preview", "execute"} {
		request := appJSONRequest(t, application, session, "/api/v1/assistant/"+path, previewBody)
		request.Header.Del(localhttp.CSRFHeader)
		if got := do(t, client, request); got.StatusCode != http.StatusForbidden {
			t.Fatalf("missing CSRF: %d", got.StatusCode)
		}
	}
	if modelCalls.Load() != 0 {
		t.Fatal("unauthorized requests reached model")
	}
	for _, body := range []string{
		"{\"collectionId\":\"collection-a\",\"requestText\":\"\xff查找方案\"}",
		`{"collectionId":"collection-a","requestText":"查找方案","collectionId":"collection-b"}`,
		`{"CollectionId":"collection-a","requestText":"查找方案"}`,
		`{"collectionId":"collection-a","requestText":"查找方案","searchQuery":"绕过模型"}`,
	} {
		if got := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", body)); got.StatusCode != 400 {
			t.Fatalf("invalid preview accepted: %d %s", got.StatusCode, got.body)
		}
	}
	if modelCalls.Load() != 0 {
		t.Fatal("invalid requests reached model")
	}
	previewResponse := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", previewBody))
	if previewResponse.StatusCode != 200 {
		t.Fatalf("preview: %d %s", previewResponse.StatusCode, previewResponse.body)
	}
	var plan assistant.Preview
	if err := json.Unmarshal(previewResponse.body, &plan); err != nil {
		t.Fatal(err)
	}
	if !validPlanID(plan.PlanID) || plan.CollectionID != "collection-a" || plan.SearchQuery != "部署方案" || plan.ProviderConfigVersion != 1 || plan.PromptVersion != assistant.PromptVersion {
		t.Fatalf("preview binding: %#v", plan)
	}
	executeBody := `{"planId":"` + plan.PlanID + `"}`
	for _, extra := range []string{`,"collectionId":"collection-b"`, `,"searchQuery":"其他内容"`} {
		body := strings.TrimSuffix(executeBody, "}") + extra + "}"
		if got := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/execute", body)); got.StatusCode != 400 {
			t.Fatal("execute accepted overridden plan fields")
		}
	}
	executed := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/execute", executeBody))
	if executed.StatusCode != 200 {
		t.Fatalf("execute: %d %s", executed.StatusCode, executed.body)
	}
	var results assistantSearchView
	if err := json.Unmarshal(executed.body, &results); err != nil {
		t.Fatal(err)
	}
	if len(results.Hits) != 1 || results.Hits[0].DocumentID != documentIDs[0] || results.Hits[0].DocumentTitle != "collection-a" ||
		!strings.Contains(results.Hits[0].Snippet, "部署方案") || !results.Hits[0].SnippetTruncated {
		t.Fatalf("scoped original-text result: %#v", results)
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("execute called model again: %d", modelCalls.Load())
	}
	// Execution reads current members, not stale text cached at preview time.
	collection, err := application.database.GetCollection(t.Context(), "collection-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := application.database.RemoveDocumentFromCollectionExpected(t.Context(), "collection-a", documentIDs[0], collection.Revision); err != nil {
		t.Fatal(err)
	}
	removed := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/execute", executeBody))
	if removed.StatusCode != 200 || !bytes.Contains(removed.body, []byte(`"hits":[]`)) {
		t.Fatalf("stale members: %d %s", removed.StatusCode, removed.body)
	}
	if _, err := application.database.SaveOllamaConfig(t.Context(), store.SaveOllamaConfigParams{
		ExpectedVersion: 1, Endpoint: provider.URL, Model: "test-planner", Timeout: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if got := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/execute", executeBody)); got.StatusCode != 409 {
		t.Fatalf("changed config: %d", got.StatusCode)
	}
	modelOutput.Store(`{"action":"search_collection","searchQuery":"部署方案","searchQuery":"其他内容","message":""}`)
	if got := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", previewBody)); got.StatusCode != 503 {
		t.Fatalf("invalid model plan: %d", got.StatusCode)
	}
	shutdownTestApp(t, application)
}

func TestAssistantMatchedSnippetKeepsOriginalMatchAndBounds(t *testing.T) {
	for _, sample := range []struct{ name, content, query, want string }{
		{"chinese tail", strings.Repeat("前", 900) + "部署方案" + strings.Repeat("后", 20), "部署方案", "部署方案"},
		{"case insensitive", strings.Repeat("前", 800) + "Deploy PLAN" + strings.Repeat("后", 300), "deploy plan", "Deploy PLAN"},
		{"unicode byte lengths", strings.Repeat("前", 800) + "Kelvin plan" + strings.Repeat("后", 300), "kelvin plan", "Kelvin plan"},
		{"multiple matches", strings.Repeat("前", 800) + "部署方案" + strings.Repeat("后", 300) + "部署方案", "部署方案", "部署方案"},
		{"missing fallback", strings.Repeat("前", 900), "不存在", "前"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			snippet, truncated := matchedSnippet(sample.content, sample.query)
			if !truncated || !utf8.ValidString(snippet) || len(snippet) > maxSnippetBytes || !strings.Contains(snippet, sample.want) || !strings.Contains(sample.content, snippet) {
				t.Fatalf("invalid snippet: bytes=%d truncated=%v", len(snippet), truncated)
			}
		})
	}
	content := strings.Repeat("前", 900) + "部署方案"
	prefix, _ := boundedSnippet(content)
	if strings.Contains(prefix, "部署方案") {
		t.Fatal("legacy prefix behavior unexpectedly changed")
	}
}

func TestSearchValidationMatchesStoreContract(t *testing.T) {
	for _, query := range []string{"部署", " 部署方案 ", "a\"b", "a OR b", "", "\xffabc", strings.Repeat("中", 342)} {
		_, err := store.NormalizeSearchQuery(query)
		if validSearch(query) != (err == nil) {
			t.Fatalf("search validation drift for %q", query)
		}
	}
}
