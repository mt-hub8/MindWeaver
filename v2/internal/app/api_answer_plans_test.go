package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

// Only provider output is simulated. The routes, session/CSRF validation,
// question-plan cache, ingestion, scoped retrieval, RAG and SQLite are real.
func TestAnswerPlanHTTPAuthBindingGroundedAnswerAndDurableReplay(t *testing.T) {
	const question = "部署方案要求什么时候验收？"
	const answerText = "验收时间为周三十点。[1]"
	mainContent := strings.Repeat("前", 800) + "部署方案：验收时间为周三十点。" + strings.Repeat("后", 50)
	if len(mainContent) <= maxSnippetBytes {
		t.Fatal("fixture must exercise complete context beyond display snippet bounds")
	}
	var plannerCalls, answerCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" {
			t.Errorf("unexpected provider route: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var request struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Options map[string]any `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != "question-test-model" || request.Stream ||
			len(request.Messages) != 1 || request.Messages[0].Role != "user" {
			t.Errorf("invalid concrete provider request: %#v, %v", request, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		prompt := request.Messages[0].Content
		output := `{"action":"search_collection","searchQuery":"部署方案","message":""}`
		if request.Options == nil {
			plannerCalls.Add(1)
			quoted, _ := json.Marshal(question)
			if prompt != assistant.QuestionPromptPrefix()+string(quoted) {
				t.Errorf("planner did not receive the dedicated prompt and normalized original question: %s", prompt)
			}
		} else {
			answerCalls.Add(1)
			if !reflect.DeepEqual(request.Options, map[string]any{"temperature": float64(0), "seed": float64(42), "num_predict": float64(384)}) {
				t.Errorf("grounded generation controls changed: %#v", request.Options)
			}
			questionMarker, sourceMarker := "\n原问题：", "\n资料：\n"
			questionStart, sourceStart := strings.LastIndex(prompt, questionMarker), strings.LastIndex(prompt, sourceMarker)
			if questionStart < 0 || sourceStart <= questionStart {
				t.Errorf("missing actual prompt boundaries: %s", prompt)
				http.Error(w, "missing context", http.StatusBadRequest)
				return
			}
			var actualQuestion string
			if err := json.Unmarshal([]byte(prompt[questionStart+len(questionMarker):sourceStart]), &actualQuestion); err != nil || actualQuestion != question {
				t.Errorf("answer model received search words instead of original question: %q, %v", actualQuestion, err)
			}
			var sources []struct {
				Citation int    `json:"citation"`
				Title    string `json:"title"`
				Content  string `json:"content"`
			}
			if err := json.NewDecoder(strings.NewReader(prompt[sourceStart+len(sourceMarker):])).Decode(&sources); err != nil || len(sources) != 1 ||
				sources[0].Citation != 1 || sources[0].Title != "项目部署方案" || sources[0].Content != mainContent {
				t.Errorf("answer received truncated or foreign context: %#v, %v", sources, err)
			}
			if strings.Contains(prompt, "异集合保密标记") {
				t.Error("foreign collection text reached answer provider")
			}
			output = answerText
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"done": true, "done_reason": "stop", "message": map[string]string{"role": "assistant", "content": output}})
	}))
	t.Cleanup(provider.Close)
	root := t.TempDir()
	application := startTestApp(t, Options{ConfigPath: filepath.Join(root, "mindweaver.json"), FirstRunVaultRoot: "vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper")})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	configure := ragJSONRequest(t, application, session, http.MethodPut, "/api/v1/ollama", map[string]any{
		"expectedVersion": 0, "endpoint": provider.URL, "model": "question-test-model", "timeoutMilliseconds": 1000,
	})
	if got := do(t, client, configure); got.StatusCode != http.StatusOK {
		t.Fatalf("configure: %d %s", got.StatusCode, got.body)
	}
	for _, id := range []string{"selected-collection", "foreign-collection", "empty-collection"} {
		if _, err := application.database.CreateCollection(t.Context(), id, id); err != nil {
			t.Fatal(err)
		}
	}
	var mainDocumentID string
	for _, document := range []struct{ scope, title, content string }{
		{"selected-collection", "项目部署方案", mainContent},
		{"foreign-collection", "同名部署方案", "部署方案：异集合保密标记，验收时间为周五。"},
	} {
		upload := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload", strings.NewReader(document.content))
		upload.Header.Set("Content-Type", "application/octet-stream")
		upload.Header.Set("Idempotency-Key", "upload-"+document.scope)
		setUploadMetadata(upload, document.title, "notes.txt")
		got := do(t, client, upload)
		if got.StatusCode != http.StatusAccepted {
			t.Fatalf("upload: %d %s", got.StatusCode, got.body)
		}
		var accepted struct {
			DocumentID string `json:"documentId"`
			JobID      string `json:"jobId"`
		}
		if err := json.Unmarshal(got.body, &accepted); err != nil {
			t.Fatal(err)
		}
		waitForJob(t, client, application, session, accepted.JobID, "succeeded")
		if err := application.database.AddDocumentToCollection(t.Context(), document.scope, accepted.DocumentID); err != nil {
			t.Fatal(err)
		}
		if document.scope == "selected-collection" {
			mainDocumentID = accepted.DocumentID
		}
	}
	conversation := createRAGConversation(t, client, application, session, "planned-conversation", "自然问题回归")
	newRequest := func(path, body string) *http.Request {
		request := appJSONRequest(t, application, session, path, body)
		request.Header.Set("Idempotency-Key", "planned-answer-key")
		return request
	}
	previewBody := `{"scopeCollectionId":"selected-collection","question":"部署方案要求什么时候验收？"}`
	confirmBody := `{"conversationId":"` + conversation.ID + `","expectedRevision":0,"planId":"` + strings.Repeat("a", 32) + `","question":"部署方案要求什么时候验收？"}`
	for _, endpoint := range []struct{ path, body string }{
		{"/api/v1/assistant/answer-plans", previewBody}, {"/api/v1/assistant/answers", confirmBody},
	} {
		unauth := newRequest(endpoint.path, endpoint.body)
		unauth.Header.Del("Cookie")
		if got := do(t, client, unauth); got.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d", endpoint.path, got.StatusCode)
		}
		csrf := newRequest(endpoint.path, endpoint.body)
		csrf.Header.Del(localhttp.CSRFHeader)
		if got := do(t, client, csrf); got.StatusCode != http.StatusForbidden {
			t.Fatalf("missing CSRF %s: %d", endpoint.path, got.StatusCode)
		}
		if got := do(t, client, newRequest(endpoint.path+"?scopeCollectionId=foreign-collection", endpoint.body)); got.StatusCode != http.StatusBadRequest {
			t.Fatalf("query override %s: %d", endpoint.path, got.StatusCode)
		}
	}
	for _, invalid := range []string{
		`{"scopeCollectionId":"selected-collection","question":"部署"}`,
		`{"scopeCollectionId":null,"question":"部署方案"}`,
		`{"scopeCollectionId":"selected-collection","question":"部署方案","question":"其他资料"}`,
		`{"scopeCollectionId":"selected-collection","Question":"部署方案"}`,
		`{"scopeCollectionId":"selected-collection","question":"部署方案","searchQuery":"旁路搜索"}`,
		"{\"scopeCollectionId\":\"selected-collection\",\"question\":\"\xff部署方案\"}",
		`{"scopeCollectionId":"selected-collection","question":"` + strings.Repeat("界", 342) + `"}`,
	} {
		if got := do(t, client, newRequest("/api/v1/assistant/answer-plans", invalid)); got.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid preview: %d %s", got.StatusCode, got.body)
		}
	}
	for _, extra := range []string{`,"scopeCollectionId":"foreign-collection"`, `,"searchQuery":"其他资料"`, `,"question":"篡改问题"`, `,"ExpectedRevision":0`} {
		body := strings.TrimSuffix(confirmBody, "}") + extra + "}"
		if got := do(t, client, newRequest("/api/v1/assistant/answers", body)); got.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid confirmation: %d %s", got.StatusCode, got.body)
		}
	}
	if plannerCalls.Load() != 0 || answerCalls.Load() != 0 {
		t.Fatal("rejected auth or strict inputs reached provider")
	}
	previewResponse := do(t, client, newRequest("/api/v1/assistant/answer-plans", previewBody))
	var plan answerPlanView
	if previewResponse.StatusCode != http.StatusOK || json.Unmarshal(previewResponse.body, &plan) != nil || !validPlanID(plan.PlanID) ||
		plan.Action != assistant.ActionSearchCollection || plan.SearchQuery != "部署方案" || plan.ScopeCollectionID != "selected-collection" ||
		plan.ProviderConfigVersion != 1 || plan.Provider != "ollama" || plan.Model != "question-test-model" || plan.PromptSHA256 != assistant.QuestionPromptSHA256() {
		t.Fatalf("bound question plan: %d %s", previewResponse.StatusCode, previewResponse.body)
	}
	confirmBody = strings.Replace(confirmBody, strings.Repeat("a", 32), plan.PlanID, 1)
	tampered := strings.Replace(confirmBody, question, "部署方案由谁负责？", 1)
	if got := do(t, client, newRequest("/api/v1/assistant/answers", tampered)); got.StatusCode != http.StatusConflict {
		t.Fatalf("changed planned question: %d %s", got.StatusCode, got.body)
	}
	if plannerCalls.Load() != 1 || answerCalls.Load() != 0 {
		t.Fatal("preview/tampering invoked answer provider")
	}
	if messages, err := application.database.ListConversationMessages(t.Context(), conversation.ID, nil, 10); err != nil || len(messages.Items) != 0 {
		t.Fatalf("tampered question created durable messages: %#v, %v", messages, err)
	}
	answered := do(t, client, newRequest("/api/v1/assistant/answers", confirmBody))
	var payload struct {
		Answer answerView `json:"answer"`
	}
	if answered.StatusCode != http.StatusOK || json.Unmarshal(answered.body, &payload) != nil {
		t.Fatalf("answer: %d %s", answered.StatusCode, answered.body)
	}
	answer := payload.Answer
	wantRetrieval := &answerRetrievalView{PlanID: plan.PlanID, SearchQuery: plan.SearchQuery, PlannerProvider: plan.Provider,
		PlannerModel: plan.Model, PlannerConfigVersion: plan.ProviderConfigVersion, PlannerPromptSHA256: plan.PromptSHA256}
	if answer.Status != string(store.MessageCompleted) || answer.Question != question || answer.Content != answerText ||
		answer.ScopeCollectionID == nil || *answer.ScopeCollectionID != plan.ScopeCollectionID || !reflect.DeepEqual(answer.Retrieval, wantRetrieval) ||
		len(answer.Sources) != 1 || answer.Sources[0].DocumentID != mainDocumentID || answer.Sources[0].Content != mainContent ||
		!reflect.DeepEqual(answer.Citations, []citationView{{Occurrence: 1, Position: 1}}) {
		t.Fatalf("grounded answer, scope, or provenance changed: %#v", answer)
	}
	if plannerCalls.Load() != 1 || answerCalls.Load() != 1 {
		t.Fatalf("expected one planner and one answer call, got %d/%d", plannerCalls.Load(), answerCalls.Load())
	}
	replayed := do(t, client, newRequest("/api/v1/assistant/answers", confirmBody))
	if replayed.StatusCode != http.StatusOK || !bytes.Equal(answered.body, replayed.body) || plannerCalls.Load() != 1 || answerCalls.Load() != 1 {
		t.Fatalf("same-key replay changed result or regenerated: %d %s", replayed.StatusCode, replayed.body)
	}
	if got := do(t, client, newRequest("/api/v1/assistant/answers", tampered)); got.StatusCode != http.StatusConflict {
		t.Fatalf("same-key changed body: %d %s", got.StatusCode, got.body)
	}
	if plannerCalls.Load() != 1 || answerCalls.Load() != 1 {
		t.Fatal("changed-body replay called provider")
	}
	history := do(t, client, appRequest(t, application, session, http.MethodGet, "/api/v1/conversations/messages?conversation_id="+url.QueryEscape(conversation.ID)+"&limit=50", nil))
	var messages struct {
		Items []messageView `json:"messages"`
	}
	if history.StatusCode != http.StatusOK || json.Unmarshal(history.body, &messages) != nil || len(messages.Items) != 2 ||
		messages.Items[0].Content != question || messages.Items[0].Retrieval != nil || messages.Items[1].ID != answer.ID ||
		!reflect.DeepEqual(messages.Items[1].Retrieval, wantRetrieval) || !reflect.DeepEqual(messages.Items[1].Sources, answer.Sources) {
		t.Fatalf("durable original question/provenance history: %d %s", history.StatusCode, history.body)
	}
	// An executable plan for an empty collection must not reuse outside hits
	// or call the answer model even though other collections match its query.
	emptyPreview := do(t, client, newRequest("/api/v1/assistant/answer-plans", strings.Replace(previewBody, "selected-collection", "empty-collection", 1)))
	var emptyPlan answerPlanView
	if emptyPreview.StatusCode != http.StatusOK || json.Unmarshal(emptyPreview.body, &emptyPlan) != nil {
		t.Fatalf("empty scope preview: %d %s", emptyPreview.StatusCode, emptyPreview.body)
	}
	emptyConversation := createRAGConversation(t, client, application, session, "empty-conversation", "空范围")
	emptyRequest := ragJSONRequest(t, application, session, http.MethodPost, "/api/v1/assistant/answers", map[string]any{
		"conversationId": emptyConversation.ID, "expectedRevision": 0, "planId": emptyPlan.PlanID, "question": question,
	})
	emptyRequest.Header.Set("Idempotency-Key", "empty-answer")
	empty := do(t, client, emptyRequest)
	if empty.StatusCode != http.StatusOK || !bytes.Contains(empty.body, []byte(`"limitationCode":"NO_CONTEXT"`)) ||
		!bytes.Contains(empty.body, []byte(`"sources":[]`)) || plannerCalls.Load() != 2 || answerCalls.Load() != 1 {
		t.Fatalf("empty scoped answer widened or generated: %d %s; calls=%d/%d", empty.StatusCode, empty.body, plannerCalls.Load(), answerCalls.Load())
	}
	shutdownTestApp(t, application)
}
