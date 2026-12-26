package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type assistantAPI interface {
	Preview(context.Context, string, string) (assistant.Preview, error)
	Execute(context.Context, string) (assistant.Result, error)
}

type plannerConfigReader interface {
	GetActiveOllamaConfig(context.Context) (store.OllamaConfig, error)
}

// ollamaPlanner reuses the existing versioned local configuration and transport.
// The assistant owns the plan contract; the persisted Ask workflow stays separate.
type ollamaPlanner struct {
	configs      plannerConfigReader
	questionMode bool
}

func (planner ollamaPlanner) CurrentVersion(ctx context.Context) (int64, error) {
	config, err := planner.configs.GetActiveOllamaConfig(ctx)
	return config.Version, err
}

func (planner ollamaPlanner) Plan(ctx context.Context, requestText string) (assistant.GeneratedPlan, error) {
	config, err := planner.configs.GetActiveOllamaConfig(ctx)
	if err != nil {
		return assistant.GeneratedPlan{}, err
	}
	client, err := ollama.New(ollama.Options{BaseURL: config.Endpoint, Model: config.Model, Timeout: config.Timeout})
	if err != nil {
		return assistant.GeneratedPlan{}, err
	}
	defer client.CloseIdleConnections()
	prompt := assistant.Prompt(requestText)
	version, digest := assistant.PromptVersion, assistant.PromptSHA256()
	if planner.questionMode {
		quoted, _ := json.Marshal(requestText)
		prompt = assistant.QuestionPromptPrefix() + string(quoted)
		version, digest = assistant.QuestionPromptVersion, assistant.QuestionPromptSHA256()
	}
	raw, err := client.Generate(ctx, prompt)
	if err != nil {
		return assistant.GeneratedPlan{}, err
	}
	plan, err := assistant.DecodePlan(raw)
	if err != nil {
		return assistant.GeneratedPlan{}, err
	}
	return assistant.GeneratedPlan{Plan: plan, ProviderConfigVersion: config.Version, Model: config.Model,
		Provider: "ollama", PromptVersion: version, PromptSHA256: digest}, nil
}

func (api *API) previewAssistant(response http.ResponseWriter, request *http.Request) {
	request = beginAssistantRequest(response, request)
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "整理搜索词的请求无效。")
		return
	}
	var input struct {
		CollectionID string `json:"collectionId"`
		RequestText  string `json:"requestText"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.CollectionID) ||
		!utf8.ValidString(input.RequestText) || len(input.RequestText) > assistant.MaxRequestBytes || strings.TrimSpace(input.RequestText) == "" {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择资料集，并提供不超过 4096 UTF-8 字节的查找需求。")
		return
	}
	preview, err := api.assistant.Preview(request.Context(), input.CollectionID, input.RequestText)
	if err != nil {
		code, detail := classifyAssistantError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusOK, preview)
}

type assistantSearchView struct {
	PlanID       string          `json:"planId"`
	CollectionID string          `json:"collectionId"`
	SearchQuery  string          `json:"searchQuery"`
	Hits         []searchHitView `json:"hits"`
}

func (api *API) executeAssistant(response http.ResponseWriter, request *http.Request) {
	request = beginAssistantRequest(response, request)
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "查找建议词的请求无效。")
		return
	}
	var input struct {
		PlanID string `json:"planId"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validPlanID(input.PlanID) {
		api.problem(response, request, transport.CodeInvalidArgument, "搜索词建议已失效，请重新整理。")
		return
	}
	result, err := api.assistant.Execute(request.Context(), input.PlanID)
	if err != nil {
		code, detail := classifyAssistantError(err)
		api.problem(response, request, code, detail)
		return
	}
	view := assistantSearchView{PlanID: result.Preview.PlanID, CollectionID: result.Preview.CollectionID,
		SearchQuery: result.Preview.SearchQuery, Hits: make([]searchHitView, 0, len(result.Hits))}
	for _, hit := range result.Hits {
		snippet, truncated := matchedSnippet(hit.Content, view.SearchQuery)
		view.Hits = append(view.Hits, searchHitView{ChunkID: hit.ChunkID, DocumentID: hit.DocumentID,
			DocumentTitle: hit.DocumentTitle, RevisionID: hit.RevisionID, Ordinal: hit.Ordinal, Snippet: snippet, SnippetTruncated: truncated, Rank: hit.Rank})
	}
	body, err := json.Marshal(view)
	if err != nil || len(body)+1 > maxSearchJSON {
		api.problem(response, request, transport.CodeResourceLimit, "搜索结果超过响应上限。")
		return
	}
	writeEncodedJSON(response, http.StatusOK, append(body, '\n'))
}

func validPlanID(value string) bool {
	return len(value) == 32 && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}

func classifyAssistantError(err error) (transport.ErrorCode, string) {
	switch {
	case errors.Is(err, assistant.ErrInvalidRequest), errors.Is(err, assistant.ErrPlanNotExecutable):
		return transport.CodeInvalidArgument, "当前建议不能直接查找，请根据提示重新整理搜索词。"
	case errors.Is(err, assistant.ErrPlanExpired):
		return transport.CodeNotFound, "搜索词建议已过期，请重新整理。"
	case errors.Is(err, assistant.ErrConfigChanged):
		return transport.CodeConflict, "模型配置已改变，请重新整理搜索词。"
	case errors.Is(err, assistant.ErrQuestionChanged):
		return transport.CodeConflict, "问题已改变，请重新查看搜索词。"
	case errors.Is(err, assistant.ErrInvalidPlan):
		return transport.CodeServiceUnavailable, "模型返回的搜索词未通过校验，请调整需求后重试。"
	case errors.Is(err, assistant.ErrBusy), errors.Is(err, assistant.ErrClosed):
		return transport.CodeServiceUnavailable, "资料查找助手暂时繁忙或正在关闭，请稍后重试。"
	default:
		return classifyError(err)
	}
}

// matchedSnippet selects original text around the first literal match. Unicode
// case folding covers case-insensitive hits without indexing a lowercased copy
// by original byte offsets. A non-literal FTS match safely falls back to prefix.
func matchedSnippet(content, query string) (string, bool) {
	normalized := strings.ToValidUTF8(content, "\uFFFD")
	if len(normalized) <= maxSnippetBytes || query == "" {
		return boundedSnippet(content)
	}
	runes, needle := []rune(normalized), []rune(query)
	matchStart, matchEnd, offset := -1, -1, 0
	for index, r := range runes {
		if index+len(needle) > len(runes) {
			break
		}
		candidate := string(runes[index : index+len(needle)])
		if strings.EqualFold(candidate, query) {
			matchStart, matchEnd = offset, offset+len(candidate)
			break
		}
		offset += utf8.RuneLen(r)
	}
	if matchStart < 0 || matchEnd-matchStart > maxSnippetBytes {
		return boundedSnippet(content)
	}
	padding := (maxSnippetBytes - (matchEnd - matchStart)) / 2
	start := max(0, matchStart-padding)
	if len(normalized)-start < maxSnippetBytes {
		start = max(0, len(normalized)-maxSnippetBytes)
	}
	for start > 0 && !utf8.RuneStart(normalized[start]) {
		start++
	}
	end := min(len(normalized), start+maxSnippetBytes)
	for end < len(normalized) && !utf8.RuneStart(normalized[end]) {
		end--
	}
	return normalized[start:end], normalized != content || start > 0 || end < len(normalized)
}
