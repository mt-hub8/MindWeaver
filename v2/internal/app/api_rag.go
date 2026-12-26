package app

import (
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type conversationView struct {
	ID              string  `json:"id"`
	Title           string  `json:"title"`
	Revision        int64   `json:"revision"`
	PendingAnswer   bool    `json:"pendingAnswer"`
	PendingAnswerID *string `json:"pendingAnswerId"`
	CreatedAt       string  `json:"createdAt"`
	UpdatedAt       string  `json:"updatedAt"`
}

type answerSourceView struct {
	Position      int    `json:"position"`
	ChunkID       string `json:"chunkId"`
	DocumentID    string `json:"documentId"`
	RevisionID    string `json:"revisionId"`
	ChunkOrdinal  int    `json:"chunkOrdinal"`
	ContentHash   string `json:"contentHash"`
	DocumentTitle string `json:"documentTitle"`
	Content       string `json:"content"`
}

type citationView struct {
	Occurrence int `json:"occurrence"`
	Position   int `json:"position"`
}

type answerRetrievalView struct {
	PlanID               string `json:"planId"`
	SearchQuery          string `json:"searchQuery"`
	PlannerProvider      string `json:"plannerProvider"`
	PlannerModel         string `json:"plannerModel"`
	PlannerConfigVersion int64  `json:"plannerConfigVersion"`
	PlannerPromptSHA256  string `json:"plannerPromptSha256"`
}

func viewRetrieval(value *store.AnswerRetrieval) *answerRetrievalView {
	if value == nil {
		return nil
	}
	return &answerRetrievalView{value.PlanID, value.SearchQuery, value.PlannerProvider, value.PlannerModel, value.PlannerConfigVersion, value.PlannerPromptSHA256}
}

type answerView struct {
	Retrieval             *answerRetrievalView `json:"retrieval"`
	ID                    string               `json:"id"`
	ConversationID        string               `json:"conversationId"`
	ConversationRevision  int64                `json:"conversationRevision"`
	Question              string               `json:"question"`
	Status                string               `json:"status"`
	Content               string               `json:"content"`
	ProviderConfigVersion int64                `json:"providerConfigVersion"`
	ScopeCollectionID     *string              `json:"scopeCollectionId"`
	LimitationCode        string               `json:"limitationCode"`
	ErrorCode             string               `json:"errorCode"`
	CreatedAt             string               `json:"createdAt"`
	CompletedAt           *string              `json:"completedAt"`
	ReconcileAfter        string               `json:"reconcileAfter"`
	Sources               []answerSourceView   `json:"sources"`
	Citations             []citationView       `json:"citations"`
}

type messageView struct {
	Retrieval             *answerRetrievalView `json:"retrieval"`
	ID                    string               `json:"id"`
	ConversationID        string               `json:"conversationId"`
	Ordinal               int                  `json:"ordinal"`
	Role                  string               `json:"role"`
	Status                string               `json:"status"`
	Content               string               `json:"content"`
	ProviderConfigVersion int64                `json:"providerConfigVersion"`
	ScopeCollectionID     *string              `json:"scopeCollectionId"`
	LimitationCode        string               `json:"limitationCode"`
	ErrorCode             string               `json:"errorCode"`
	CreatedAt             string               `json:"createdAt"`
	CompletedAt           *string              `json:"completedAt"`
	ReconcileAfter        *string              `json:"reconcileAfter"`
	Sources               []answerSourceView   `json:"sources"`
	Citations             []citationView       `json:"citations"`
}

func (api *API) ask(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "提交问题的请求无效。")
		return
	}
	key, ok := api.idempotencyKey(response, request)
	if !ok {
		return
	}
	var body struct {
		ConversationID    string  `json:"conversationId"`
		ExpectedRevision  *int64  `json:"expectedRevision"`
		Question          string  `json:"question"`
		ScopeCollectionID *string `json:"scopeCollectionId"`
	}
	if err := decodeStrictJSON(request, &body); err != nil || !validIdentifier(body.ConversationID) || body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || !validDisplay(body.Question, rag.MaxQuestionBytes) || (body.ScopeCollectionID != nil && !validIdentifier(*body.ScopeCollectionID)) {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择会话和有效的资料范围，并输入不超过 1024 UTF-8 字节的问题。")
		return
	}
	answer, err := api.rag.Ask(request.Context(), rag.AskRequest{
		ConversationID: body.ConversationID, ExpectedRevision: *body.ExpectedRevision,
		IdempotencyKey: key, Question: body.Question, ScopeCollectionID: cloneOptionalString(body.ScopeCollectionID),
	})
	if validTerminalAnswer(answer) {
		writeJSON(response, http.StatusOK, struct {
			Answer answerView `json:"answer"`
		}{Answer: viewAnswer(answer)})
		return
	}
	if validPendingAnswer(answer) {
		response.Header().Set("Retry-After", "1")
		writeJSON(response, http.StatusAccepted, struct {
			Answer answerView `json:"answer"`
		}{Answer: viewAnswer(answer)})
		return
	}
	if err == nil {
		err = errors.New("app: Ask returned no readable durable answer")
	}
	api.serviceError(response, request, err)
}

func (api *API) answer(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "id") {
		api.problem(response, request, transport.CodeInvalidArgument, "读取回答状态的请求无效。")
		return
	}
	id, ok := oneQuery(request, "id")
	if !ok || !validIdentifier(id) {
		api.problem(response, request, transport.CodeInvalidArgument, "找不到对应的回答，请刷新历史后重试。")
		return
	}
	answer, err := api.rag.service.GetAnswer(request.Context(), id)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	status := http.StatusOK
	switch {
	case validPendingAnswer(answer):
		status = http.StatusAccepted
		response.Header().Set("Retry-After", "1")
	case validTerminalAnswer(answer):
	default:
		api.problem(response, request, transport.CodeInternal, "回答状态无法读取，请刷新历史并检查运行诊断。")
		return
	}
	writeJSON(response, status, struct {
		Answer answerView `json:"answer"`
	}{Answer: viewAnswer(answer)})
}

func viewAnswer(answer store.Answer) answerView {
	completed := optionalTime(answer.CompletedAt)
	reconcileAfter := ""
	if !answer.ReconcileAfter.IsZero() {
		reconcileAfter = formatTime(answer.ReconcileAfter)
	}
	return answerView{
		Retrieval: viewRetrieval(answer.Retrieval),
		ID:        answer.ID, ConversationID: answer.ConversationID,
		ConversationRevision: answer.ConversationRevision, Question: answer.Question,
		Status: string(answer.Status), Content: answer.Content,
		ProviderConfigVersion: answer.ProviderConfigVersion,
		ScopeCollectionID:     cloneOptionalString(answer.ScopeCollectionID),
		LimitationCode:        answer.LimitationCode, ErrorCode: answer.ErrorCode,
		CreatedAt: formatTime(answer.CreatedAt), CompletedAt: completed,
		ReconcileAfter: reconcileAfter, Sources: viewSources(answer.Sources),
		Citations: viewCitations(answer.Citations),
	}
}

func viewMessage(message store.ConversationMessage) messageView {
	return messageView{
		Retrieval: viewRetrieval(message.Retrieval),
		ID:        message.ID, ConversationID: message.ConversationID, Ordinal: message.Ordinal,
		Role: message.Role, Status: string(message.Status), Content: message.Content,
		ProviderConfigVersion: message.ProviderConfigVersion,
		ScopeCollectionID:     cloneOptionalString(message.ScopeCollectionID),
		LimitationCode:        message.LimitationCode, ErrorCode: message.ErrorCode,
		CreatedAt: formatTime(message.CreatedAt), CompletedAt: optionalTime(message.CompletedAt),
		ReconcileAfter: optionalTime(message.ReconcileAfter), Sources: viewSources(message.Sources),
		Citations: viewCitations(message.Citations),
	}
}

func viewSources(sources []store.AnswerSource) []answerSourceView {
	views := make([]answerSourceView, 0, len(sources))
	for _, source := range sources {
		views = append(views, answerSourceView{
			Position: source.Position, ChunkID: source.ChunkID, DocumentID: source.DocumentID,
			RevisionID: source.RevisionID, ChunkOrdinal: source.ChunkOrdinal,
			ContentHash: source.ContentHash, DocumentTitle: source.DocumentTitle,
			Content: source.Content,
		})
	}
	return views
}

func viewCitations(citations []store.Citation) []citationView {
	views := make([]citationView, 0, len(citations))
	for _, citation := range citations {
		views = append(views, citationView{Occurrence: citation.Occurrence, Position: citation.Position})
	}
	return views
}

func optionalTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := formatTime(*value)
	return &formatted
}

func cloneOptionalString(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func validPendingAnswer(answer store.Answer) bool {
	return validAnswerIdentity(answer) && answer.Status == store.MessagePending &&
		answer.Content == "" && answer.LimitationCode == "" && answer.ErrorCode == "" &&
		answer.CompletedAt == nil && len(answer.Citations) == 0 && validAnswerSources(answer.Sources)
}

func validTerminalAnswer(answer store.Answer) bool {
	if !validAnswerIdentity(answer) || answer.CompletedAt == nil || answer.CompletedAt.Before(answer.CreatedAt) ||
		!validDisplay(answer.Content, 256<<10) || !validAnswerSources(answer.Sources) || !validAnswerCitations(answer.Citations, len(answer.Sources)) {
		return false
	}
	switch answer.Status {
	case store.MessageCompleted:
		return answer.LimitationCode == "" && answer.ErrorCode == "" && len(answer.Sources) > 0 && len(answer.Citations) > 0
	case store.MessageRefused:
		return validOpaque(answer.LimitationCode, 64) && answer.ErrorCode == "" && len(answer.Citations) == 0
	case store.MessageFailed:
		return validOpaque(answer.LimitationCode, 64) && validOpaque(answer.ErrorCode, 64) && len(answer.Citations) == 0
	default:
		return false
	}
}

func validAnswerIdentity(answer store.Answer) bool {
	return validIdentifier(answer.ID) && validIdentifier(answer.ConversationID) &&
		answer.ConversationRevision >= 1 && answer.ProviderConfigVersion >= 1 &&
		validDisplay(answer.Question, rag.MaxQuestionBytes) && !answer.CreatedAt.IsZero() &&
		!answer.ReconcileAfter.Before(answer.CreatedAt) &&
		(answer.ScopeCollectionID == nil || validIdentifier(*answer.ScopeCollectionID))
}

func validAnswerSources(sources []store.AnswerSource) bool {
	if len(sources) > 8 {
		return false
	}
	for index, source := range sources {
		if source.Position != index+1 || !validIdentifier(source.ChunkID) ||
			!validIdentifier(source.DocumentID) || !validIdentifier(source.RevisionID) ||
			source.ChunkOrdinal < 0 || !validContentHash(source.ContentHash) ||
			!validDisplay(source.DocumentTitle, maxHeaderText) ||
			!utf8.ValidString(source.Content) || source.Content == "" || len(source.Content) > 48<<10 {
			return false
		}
	}
	return true
}

func validAnswerCitations(citations []store.Citation, sourceCount int) bool {
	if len(citations) > 100 {
		return false
	}
	for index, citation := range citations {
		if citation.Occurrence != index+1 || citation.Position < 1 || citation.Position > sourceCount {
			return false
		}
	}
	return true
}

func validContentHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
