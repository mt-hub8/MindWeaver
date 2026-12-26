package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/openaicompat"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

const maxAssistantPromptBytes = 32 << 10

var errAssistantConfig = errors.New("app: invalid assistant configuration or prompt file")

// This view exposes identity, never deployment paths or prompt contents.
type assistantConfigView struct {
	Configured            bool   `json:"configured"`
	Provider              string `json:"provider"`
	Model                 string `json:"model"`
	ProviderConfigVersion int64  `json:"providerConfigVersion"`
	PromptVersion         string `json:"promptVersion"`
	PromptSHA256          string `json:"promptSha256"`
}

type openAIPlanner struct {
	config   openaicompat.Config
	prompt   string
	identity assistantConfigView
}

// loadAssistantPlanner freezes a startup snapshot. Editing files has no effect
// on this process; restart creates a new service with an empty plan cache.
func loadAssistantPlanner(ctx context.Context, path string) (*openAIPlanner, error) {
	if ctx == nil {
		return nil, errAssistantConfig
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := readBoundedFile(path, maxJSONBodyBytes)
	if err != nil {
		return nil, errAssistantConfig
	}
	var input struct {
		Endpoint   string `json:"endpoint"`
		Model      string `json:"model"`
		TimeoutMs  *int64 `json:"timeoutMs"`
		PromptFile string `json:"promptFile"`
	}
	request, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if decodeStrictJSON(request, &input) != nil || input.TimeoutMs == nil || *input.TimeoutMs < 1 || *input.TimeoutMs > 60000 ||
		input.PromptFile == "" || !utf8.ValidString(input.PromptFile) || strings.TrimSpace(input.PromptFile) != input.PromptFile {
		return nil, errAssistantConfig
	}
	promptPath := input.PromptFile
	if !filepath.IsAbs(promptPath) {
		promptPath = filepath.Join(filepath.Dir(path), promptPath)
	}
	prompt, err := readBoundedFile(promptPath, maxAssistantPromptBytes)
	if err != nil || !utf8.Valid(prompt) || strings.TrimSpace(string(prompt)) == "" || strings.IndexFunc(string(prompt), func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) >= 0 {
		return nil, errAssistantConfig
	}
	config := openaicompat.Config{Endpoint: input.Endpoint, Model: input.Model, Timeout: time.Duration(*input.TimeoutMs) * time.Millisecond}
	client, err := openaicompat.New(config)
	if err != nil {
		return nil, errAssistantConfig
	}
	defer client.CloseIdleConnections()
	hash := sha256.Sum256(prompt)
	digest := hex.EncodeToString(hash[:])
	return &openAIPlanner{config: config, prompt: string(prompt), identity: assistantConfigView{
		Configured: true, Provider: "openai-compatible", Model: input.Model, ProviderConfigVersion: 1,
		PromptVersion: "collection-search-sha256-" + digest, PromptSHA256: digest,
	}}, nil
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errAssistantConfig
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errAssistantConfig
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errAssistantConfig
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errAssistantConfig
	}
	return data, nil
}

func (planner *openAIPlanner) CurrentVersion(ctx context.Context) (int64, error) {
	if ctx == nil {
		return 0, assistant.ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return planner.identity.ProviderConfigVersion, nil
}

func (planner *openAIPlanner) Configuration(ctx context.Context) (assistantConfigView, error) {
	if _, err := planner.CurrentVersion(ctx); err != nil {
		return assistantConfigView{}, err
	}
	return planner.identity, nil
}

func (planner *openAIPlanner) Plan(ctx context.Context, requestText string) (generated assistant.GeneratedPlan, resultErr error) {
	if ctx == nil {
		return generated, assistant.ErrInvalidRequest
	}
	started := time.Now()
	requestID := assistantRequestID(ctx)
	if requestID == "" {
		requestID = newRequestID()
	}
	upstreamID := ""
	defer func() {
		result := "valid_plan"
		if resultErr != nil {
			result = "failed"
		}
		log.Printf("assistant_model requestId=%q upstreamRequestId=%q model=%q promptSha256=%s result=%s elapsedMs=%d",
			requestID, upstreamID, planner.identity.Model, planner.identity.PromptSHA256, result, time.Since(started).Milliseconds())
	}()
	client, err := openaicompat.New(planner.config)
	if err != nil {
		return generated, err
	}
	defer client.CloseIdleConnections()
	quoted, _ := json.Marshal(requestText)
	ctx = openaicompat.WithRequestID(ctx, requestID)
	completion, err := client.Generate(ctx, planner.prompt+string(quoted))
	if err != nil {
		return generated, err
	}
	upstreamID = completion.RequestID
	plan, err := assistant.DecodePlan(completion.Content)
	if err != nil {
		return generated, err
	}
	return assistant.GeneratedPlan{Plan: plan, Model: planner.identity.Model, ProviderConfigVersion: 1,
		Provider: planner.identity.Provider, PromptVersion: planner.identity.PromptVersion, PromptSHA256: planner.identity.PromptSHA256}, nil
}

func (planner ollamaPlanner) Configuration(ctx context.Context) (assistantConfigView, error) {
	view := assistantConfigView{Provider: "ollama", PromptVersion: assistant.PromptVersion, PromptSHA256: assistant.PromptSHA256()}
	config, err := planner.configs.GetActiveOllamaConfig(ctx)
	if errors.Is(err, store.ErrOllamaNotConfigured) {
		return view, nil
	}
	if err != nil {
		return assistantConfigView{}, err
	}
	view.Configured, view.Model, view.ProviderConfigVersion = true, config.Model, config.Version
	return view, nil
}

func (api *API) assistantConfiguration(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "读取查找助手配置的请求无效。")
		return
	}
	read := api.assistantConfig
	if read == nil {
		read = (ollamaPlanner{configs: api.rag.service}).Configuration
	}
	view, err := read(request.Context())
	if err != nil {
		code, detail := classifyAssistantError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusOK, view)
}

type assistantRequestIDKey struct{}

func assistantRequestID(ctx context.Context) string {
	if ctx != nil {
		if id, ok := ctx.Value(assistantRequestIDKey{}).(string); ok {
			return id
		}
	}
	return ""
}

func beginAssistantRequest(response http.ResponseWriter, request *http.Request) *http.Request {
	id := newRequestID()
	response.Header().Set("X-Request-Id", id)
	return request.WithContext(context.WithValue(request.Context(), assistantRequestIDKey{}, id))
}
