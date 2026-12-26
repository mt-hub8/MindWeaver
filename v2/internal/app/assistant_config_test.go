package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

func writeAssistantFixture(t *testing.T, directory, endpoint, prompt string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "prompt.txt"), []byte(prompt), 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"endpoint": endpoint, "model": "served-model", "timeoutMs": 1000, "promptFile": "prompt.txt"})
	path := filepath.Join(directory, "assistant.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAssistantCustomConfigurationSnapshotAndHTTP(t *testing.T) {
	var calls atomic.Int32
	var upstreamID atomic.Value
	var bad atomic.Bool
	prompt := "Frozen instructions. Request: "
	requestText := "查找部署方案"
	quoted, _ := json.Marshal(requestText)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"object":"list","data":[{"id":"served-model"}]}`)
			return
		}
		calls.Add(1)
		var input struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Messages) != 1 || input.Messages[0].Content != prompt+string(quoted) {
			t.Error("frozen prompt/request changed")
		}
		id := r.Header.Get("X-Request-Id")
		if id == "" {
			t.Error("missing request correlation")
		}
		upstreamID.Store(id)
		w.Header().Set("X-Request-Id", id)
		if bad.Load() {
			fmt.Fprint(w, `{"error":{"message":"private-upstream-canary"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "chat.completion", "model": "served-model", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": `{"action":"search_collection","searchQuery":"部署方案","message":""}`}}}})
	}))
	defer provider.Close()
	root := t.TempDir()
	path := writeAssistantFixture(t, root, provider.URL, prompt)
	application := startTestApp(t, Options{ConfigPath: filepath.Join(root, "app.json"), AssistantConfigPath: path, FirstRunVaultRoot: "vault", PDFHelperPath: filepath.Join(root, "missing")})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	if _, err := application.database.CreateCollection(t.Context(), "selected", "selected"); err != nil {
		t.Fatal(err)
	}
	readConfig := func() assistantConfigView {
		response := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/assistant/config", nil))
		if response.StatusCode != 200 {
			t.Fatalf("config: %d %s", response.StatusCode, response.body)
		}
		for _, secret := range []string{path, provider.URL, prompt} {
			if strings.Contains(string(response.body), secret) {
				t.Fatal("deployment detail leaked")
			}
		}
		var view assistantConfigView
		if err := json.Unmarshal(response.body, &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	view := readConfig()
	hash := sha256.Sum256([]byte(prompt))
	digest := hex.EncodeToString(hash[:])
	if !view.Configured || view.Provider != "openai-compatible" || view.ProviderConfigVersion != 1 || view.Model != "served-model" || view.PromptSHA256 != digest || view.PromptVersion != "collection-search-sha256-"+digest {
		t.Fatalf("identity: %#v", view)
	}
	// Both files and the independent Ask configuration may change; this process
	// must continue to use the exact assistant snapshot loaded at startup.
	if err := os.WriteFile(filepath.Join(root, "prompt.txt"), []byte("edited prompt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := application.database.SaveOllamaConfig(t.Context(), store.SaveOllamaConfigParams{Endpoint: "http://127.0.0.1:1", Model: "other", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(); got != view {
		t.Fatal("Ollama/file edit changed custom assistant identity")
	}
	body := `{"collectionId":"selected","requestText":"` + requestText + `"}`
	response := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", body))
	if response.StatusCode != 200 {
		t.Fatalf("preview: %d %s", response.StatusCode, response.body)
	}
	var plan assistant.Preview
	if err := json.Unmarshal(response.body, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Provider != view.Provider || plan.PromptVersion != view.PromptVersion || plan.PromptSHA256 != digest || plan.CollectionID != "selected" {
		t.Fatalf("preview identity: %#v", plan)
	}
	if response.Header.Get("X-Request-Id") != upstreamID.Load().(string) {
		t.Fatal("Go/upstream IDs diverged")
	}
	executed := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/execute", `{"planId":"`+plan.PlanID+`"}`))
	if executed.StatusCode != 200 || calls.Load() != 1 {
		t.Fatalf("execute reran model or failed: %d", executed.StatusCode)
	}
	bad.Store(true)
	failed := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", body))
	var problem transport.Problem
	if json.Unmarshal(failed.body, &problem) != nil || failed.StatusCode != 503 || problem.Code != transport.CodeServiceUnavailable || problem.RequestID != upstreamID.Load().(string) {
		t.Fatalf("failure correlation: %d %s", failed.StatusCode, failed.body)
	}
	if strings.Contains(string(failed.body), "private-upstream-canary") {
		t.Fatal("provider error leaked")
	}
}

func TestAssistantConfigRejectsInvalidFilesBeforeNetwork(t *testing.T) {
	root := t.TempDir()
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"served-model"}]}`)
	}))
	defer server.Close()
	path := writeAssistantFixture(t, root, server.URL, "valid prompt: ")
	valid, _ := os.ReadFile(path)
	for name, data := range map[string][]byte{
		"unknown":   []byte(strings.TrimSuffix(string(valid), "}") + `,"extra":1}`),
		"duplicate": []byte(strings.TrimSuffix(string(valid), "}") + `,"model":"served-model"}`),
		"case":      []byte(strings.Replace(string(valid), `"model"`, `"Model"`, 1)),
		"missing":   []byte(`{}`), "null timeout": []byte(strings.Replace(string(valid), `1000`, `null`, 1)),
		"fractional":       []byte(strings.Replace(string(valid), `1000`, `1.5`, 1)),
		"too long timeout": []byte(strings.Replace(string(valid), `1000`, `60001`, 1)),
		"trailing":         append(append([]byte{}, valid...), []byte(`{}`)...), "utf8": {0xff},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadAssistantPlanner(t.Context(), path); !errors.Is(err, errAssistantConfig) {
				t.Fatalf("error=%v", err)
			}
		})
	}
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"empty": {}, "utf8": {0xff}, "large": []byte(strings.Repeat("x", maxAssistantPromptBytes+1)), "NUL": []byte("x\x00y")} {
		t.Run("prompt "+name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(root, "prompt.txt"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadAssistantPlanner(t.Context(), path); !errors.Is(err, errAssistantConfig) {
				t.Fatalf("error=%v", err)
			}
		})
	}
	if probes.Load() != 0 {
		t.Fatal("invalid local files reached provider")
	}
	if _, err := loadAssistantPlanner(context.Background(), filepath.Join(root, "missing-private-path")); !errors.Is(err, errAssistantConfig) || strings.Contains(err.Error(), root) {
		t.Fatal("file error exposed path")
	}
}

func TestAssistantOfflineProviderDoesNotBlockWorkbenchStartup(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("closed provider was called") }))
	endpoint := provider.URL
	provider.Close()
	root := t.TempDir()
	path := writeAssistantFixture(t, root, endpoint, "frozen prompt: ")
	application := startTestApp(t, Options{ConfigPath: filepath.Join(root, "app.json"), AssistantConfigPath: path, FirstRunVaultRoot: "vault", PDFHelperPath: filepath.Join(root, "missing")})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	config := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/assistant/config", nil))
	var view assistantConfigView
	if config.StatusCode != 200 || json.Unmarshal(config.body, &view) != nil || !view.Configured {
		t.Fatalf("offline configuration: %d %s", config.StatusCode, config.body)
	}
	if _, err := application.database.CreateCollection(t.Context(), "offline-scope", "offline scope"); err != nil {
		t.Fatal(err)
	}
	preview := do(t, client, appJSONRequest(t, application, session, "/api/v1/assistant/preview", `{"collectionId":"offline-scope","requestText":"查找部署方案"}`))
	if preview.StatusCode != 503 {
		t.Fatalf("offline preview: %d %s", preview.StatusCode, preview.body)
	}
	collections := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/collections", nil))
	if collections.StatusCode != 200 {
		t.Fatalf("offline model blocked collections: %d %s", collections.StatusCode, collections.body)
	}
}
