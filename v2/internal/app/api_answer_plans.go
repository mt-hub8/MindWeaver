package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type questionPlanAPI interface {
	Preview(context.Context, string, string) (assistant.Preview, error)
	ResolveQuestionPlan(context.Context, string, string) (assistant.Preview, error)
}

type answerPlanView struct {
	PlanID                string `json:"planId"`
	ScopeCollectionID     string `json:"scopeCollectionId"`
	Action                string `json:"action"`
	SearchQuery           string `json:"searchQuery"`
	Message               string `json:"message"`
	ExpiresAt             string `json:"expiresAt"`
	Provider              string `json:"provider"`
	Model                 string `json:"model"`
	ProviderConfigVersion int64  `json:"providerConfigVersion"`
	PromptVersion         string `json:"promptVersion"`
	PromptSHA256          string `json:"promptSha256"`
}

func (api *API) previewAnswerPlan(response http.ResponseWriter, request *http.Request) {
	request = beginAssistantRequest(response, request)
	var body struct {
		Question          string `json:"question"`
		ScopeCollectionID string `json:"scopeCollectionId"`
	}
	if !noUnexpectedQuery(request) || decodeStrictJSON(request, &body) != nil || !validIdentifier(body.ScopeCollectionID) {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择一个资料集并提供有效的问题。")
		return
	}
	question, err := rag.NormalizePlannedQuestion(body.Question)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "问题应为至少 3 个字符、不超过 1024 UTF-8 字节的文本。")
		return
	}
	if api.answerPlans == nil {
		api.problem(response, request, transport.CodeServiceUnavailable, "暂时无法整理回答所需的搜索词。")
		return
	}
	plan, err := api.answerPlans.Preview(request.Context(), body.ScopeCollectionID, question)
	if err != nil {
		code, detail := classifyAssistantError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusOK, answerPlanView{
		PlanID: plan.PlanID, ScopeCollectionID: plan.CollectionID, Action: plan.Action, SearchQuery: plan.SearchQuery, Message: plan.Message,
		ExpiresAt: formatTime(plan.ExpiresAt), Provider: plan.Provider, Model: plan.Model, ProviderConfigVersion: plan.ProviderConfigVersion,
		PromptVersion: plan.PromptVersion, PromptSHA256: plan.PromptSHA256,
	})
}

type plannedAnswerResolver struct{ plans questionPlanAPI }

func (resolver plannedAnswerResolver) ResolveAnswerPlan(ctx context.Context, id, question string) (rag.ResolvedAnswerPlan, error) {
	if resolver.plans == nil {
		return rag.ResolvedAnswerPlan{}, assistant.ErrClosed
	}
	plan, err := resolver.plans.ResolveQuestionPlan(ctx, id, question)
	if err != nil {
		return rag.ResolvedAnswerPlan{}, err
	}
	return rag.ResolvedAnswerPlan{ScopeCollectionID: plan.CollectionID, Retrieval: store.AnswerRetrieval{
		PlanID: plan.PlanID, SearchQuery: plan.SearchQuery, PlannerProvider: plan.Provider, PlannerModel: plan.Model,
		PlannerConfigVersion: plan.ProviderConfigVersion, PlannerPromptSHA256: plan.PromptSHA256,
	}}, nil
}

func (api *API) answerFromPlan(response http.ResponseWriter, request *http.Request) {
	request = beginAssistantRequest(response, request)
	key, ok := singleHeader(request.Header, "Idempotency-Key")
	if !ok || !validOpaque(key, 256) {
		api.problem(response, request, transport.CodeInvalidArgument, "请求无法安全提交，请重新操作。")
		return
	}
	var body struct {
		ConversationID   string `json:"conversationId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
		PlanID           string `json:"planId"`
		Question         string `json:"question"`
	}
	if !noUnexpectedQuery(request) || decodeStrictJSON(request, &body) != nil || !validIdentifier(body.ConversationID) ||
		body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || !validPlanID(body.PlanID) {
		api.problem(response, request, transport.CodeInvalidArgument, "当前搜索词建议已失效，请刷新会话后重新查看。")
		return
	}
	question, err := rag.NormalizePlannedQuestion(body.Question)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "问题应为至少 3 个字符、不超过 1024 UTF-8 字节的文本。")
		return
	}
	answer, err := api.rag.AskFromPlan(request.Context(), rag.PlannedAskRequest{
		ConversationID: body.ConversationID, ExpectedRevision: *body.ExpectedRevision, PlanID: body.PlanID, Question: question, IdempotencyKey: key,
	}, plannedAnswerResolver{plans: api.answerPlans})
	if validTerminalAnswer(answer) {
		writeJSON(response, http.StatusOK, struct {
			Answer answerView `json:"answer"`
		}{viewAnswer(answer)})
		return
	}
	if validPendingAnswer(answer) {
		response.Header().Set("Retry-After", "1")
		writeJSON(response, http.StatusAccepted, struct {
			Answer answerView `json:"answer"`
		}{viewAnswer(answer)})
		return
	}
	if err == nil {
		err = errors.New("app: planned Ask returned no durable answer")
	}
	code, detail := classifyAssistantError(err)
	api.problem(response, request, code, detail)
}
