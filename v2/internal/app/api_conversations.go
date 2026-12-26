package app

import (
	"net/http"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

func (api *API) createConversation(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "创建会话的请求无效。")
		return
	}
	key, ok := api.idempotencyKey(response, request)
	if !ok {
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	if err := decodeStrictJSON(request, &body); err != nil || !validDisplay(body.Title, maxHeaderText) {
		api.problem(response, request, transport.CodeInvalidArgument, "会话标题必须是 1 到 1024 字节的有效文本。")
		return
	}
	conversation, created, err := api.rag.service.CreateConversationIdempotent(request.Context(), key, body.Title)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(response, status, struct {
		Conversation conversationView `json:"conversation"`
		Created      bool             `json:"created"`
	}{Conversation: viewConversation(conversation), Created: created})
}

func (api *API) conversations(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "会话列表请求无效，请刷新后重试。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil || limit > 50 {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载会话的数量无效，请刷新后重试。")
		return
	}
	var after *store.HistoryCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, cursorErr := decodeAPICursor(raw, conversationCursorKind, "")
		if cursorErr != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载会话，请刷新后重试。")
			return
		}
		after = &store.HistoryCursor{CreatedAt: stamp, ID: id}
	}
	page, err := api.rag.service.ListConversations(request.Context(), after, limit)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	items := make([]conversationView, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, viewConversation(item))
	}
	next := ""
	if page.NextCursor != nil {
		next, err = encodeAPICursor(conversationCursorKind, "", page.NextCursor.CreatedAt, page.NextCursor.ID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载会话。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Conversations []conversationView `json:"conversations"`
		NextCursor    string             `json:"nextCursor,omitempty"`
	}{Conversations: items, NextCursor: next})
}

func (api *API) deleteConversation(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "删除会话的请求无效。")
		return
	}
	var body struct {
		ConversationID   string `json:"conversationId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &body); err != nil || !validIdentifier(body.ConversationID) || body.ExpectedRevision == nil || *body.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择要删除的会话，刷新后重试。")
		return
	}
	deleted, err := api.rag.service.DeleteConversation(request.Context(), body.ConversationID, *body.ExpectedRevision)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		ConversationID string `json:"conversationId"`
		Deleted        bool   `json:"deleted"`
	}{ConversationID: body.ConversationID, Deleted: deleted})
}

func (api *API) conversationMessages(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "conversation_id", "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "回答历史请求无效，请刷新后重试。")
		return
	}
	conversationID, ok := oneQuery(request, "conversation_id")
	if !ok || !validIdentifier(conversationID) {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择有效的会话。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil || limit > 50 {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载历史的数量无效，请刷新后重试。")
		return
	}
	var after *store.HistoryCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, cursorErr := decodeAPICursor(raw, conversationMessageCursorKind, conversationID)
		if cursorErr != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载回答历史，请刷新后重试。")
			return
		}
		after = &store.HistoryCursor{CreatedAt: stamp, ID: id}
	}
	page, err := api.rag.service.ListConversationMessages(request.Context(), conversationID, after, limit)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	items := make([]messageView, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, viewMessage(item))
	}
	next := ""
	if page.NextCursor != nil {
		next, err = encodeAPICursor(conversationMessageCursorKind, conversationID, page.NextCursor.CreatedAt, page.NextCursor.ID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载回答历史。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Messages   []messageView `json:"messages"`
		NextCursor string        `json:"nextCursor,omitempty"`
	}{Messages: items, NextCursor: next})
}

func viewConversation(conversation store.Conversation) conversationView {
	return conversationView{
		ID: conversation.ID, Title: conversation.Title, Revision: conversation.Revision,
		PendingAnswer: conversation.PendingAnswer, PendingAnswerID: cloneOptionalString(conversation.PendingAnswerID),
		CreatedAt: formatTime(conversation.CreatedAt), UpdatedAt: formatTime(conversation.UpdatedAt),
	}
}
