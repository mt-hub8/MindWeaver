package app

import (
	"net/http"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

func (api *API) createCollection(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "创建资料集的请求无效。")
		return
	}
	idempotency, ok := api.idempotencyKey(response, request)
	if !ok {
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validDisplay(input.Name, maxHeaderText) {
		api.problem(response, request, transport.CodeInvalidArgument, "资料集名称必须是 1 到 1024 字节的有效文本。")
		return
	}
	collection, created, err := api.service.CreateCollectionIdempotent(request.Context(), idempotency, input.Name)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(response, status, struct {
		Collection collectionView `json:"collection"`
		Created    bool           `json:"created"`
	}{Collection: viewCollection(collection), Created: created})
}

func (api *API) collections(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "资料集列表请求无效，请刷新后重试。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载资料集的数量无效，请刷新后重试。")
		return
	}
	var after *store.CollectionCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, err := decodeAPICursor(raw, collectionCursorKind, "")
		if err != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载资料集，请刷新后重试。")
			return
		}
		after = &store.CollectionCursor{CreatedAt: stamp, ID: id}
	}
	page, err := api.service.ListCollectionsPage(request.Context(), limit, after)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	items := make([]collectionView, 0, len(page.Collections))
	for _, item := range page.Collections {
		items = append(items, viewCollection(item))
	}
	var nextCursor string
	if page.Next != nil {
		nextCursor, err = encodeAPICursor(collectionCursorKind, "", page.Next.CreatedAt, page.Next.ID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载资料集。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Collections []collectionView `json:"collections"`
		NextCursor  string           `json:"nextCursor,omitempty"`
	}{Collections: items, NextCursor: nextCursor})
}

func (api *API) renameCollection(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "重命名资料集的请求无效。")
		return
	}
	var input struct {
		CollectionID     string `json:"collectionId"`
		Name             string `json:"name"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.CollectionID) ||
		!validDisplay(input.Name, maxHeaderText) || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择资料集并填写有效的新名称。")
		return
	}
	collection, changed, err := api.service.RenameCollectionExpected(
		request.Context(), input.CollectionID, input.Name, *input.ExpectedRevision,
	)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Collection collectionView `json:"collection"`
		Changed    bool           `json:"changed"`
	}{Collection: viewCollection(collection), Changed: changed})
}

func (api *API) deleteCollection(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "删除资料集的请求无效。")
		return
	}
	var input struct {
		CollectionID     string `json:"collectionId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.CollectionID) ||
		input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择要删除的资料集，然后重试。")
		return
	}
	deleted, err := api.service.DeleteCollectionExpected(request.Context(), input.CollectionID, *input.ExpectedRevision)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		CollectionID string `json:"collectionId"`
		Deleted      bool   `json:"deleted"`
	}{CollectionID: input.CollectionID, Deleted: deleted})
}

func (api *API) collectionMembers(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "collection_id", "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "资料集内容请求无效，请刷新后重试。")
		return
	}
	collectionID, ok := oneQuery(request, "collection_id")
	if !ok || !validIdentifier(collectionID) {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择有效的资料集。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载资料集内容的数量无效，请刷新后重试。")
		return
	}
	var after *store.CollectionMemberCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, err := decodeAPICursor(raw, memberCursorKind, collectionID)
		if err != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载这个资料集，请刷新后重试。")
			return
		}
		after = &store.CollectionMemberCursor{AddedAt: stamp, DocumentID: id}
	}
	page, err := api.service.ListCollectionMembersPage(request.Context(), collectionID, limit, after)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	members := make([]collectionMemberView, 0, len(page.Members))
	for _, member := range page.Members {
		members = append(members, collectionMemberView{
			Document: viewDocument(member.Document),
			AddedAt:  formatTime(member.AddedAt),
		})
	}
	var nextCursor string
	if page.Next != nil {
		nextCursor, err = encodeAPICursor(memberCursorKind, collectionID, page.Next.AddedAt, page.Next.DocumentID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载这个资料集。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Collection collectionView         `json:"collection"`
		Members    []collectionMemberView `json:"members"`
		NextCursor string                 `json:"nextCursor,omitempty"`
	}{Collection: viewCollection(page.Collection), Members: members, NextCursor: nextCursor})
}

func (api *API) addCollectionMember(response http.ResponseWriter, request *http.Request) {
	api.mutateCollectionMember(response, request, true)
}

func (api *API) removeCollectionMember(response http.ResponseWriter, request *http.Request) {
	api.mutateCollectionMember(response, request, false)
}

func (api *API) mutateCollectionMember(response http.ResponseWriter, request *http.Request, add bool) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "更新资料集内容的请求无效。")
		return
	}
	var input struct {
		CollectionID     string `json:"collectionId"`
		DocumentID       string `json:"documentId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.CollectionID) || !validIdentifier(input.DocumentID) || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择有效的资料和资料集，然后重试。")
		return
	}
	var collection store.Collection
	var changed bool
	var err error
	if add {
		collection, changed, err = api.service.AddDocumentToCollectionExpected(request.Context(), input.CollectionID, input.DocumentID, *input.ExpectedRevision)
	} else {
		collection, changed, err = api.service.RemoveDocumentFromCollectionExpected(request.Context(), input.CollectionID, input.DocumentID, *input.ExpectedRevision)
	}
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Collection collectionView `json:"collection"`
		Changed    bool           `json:"changed"`
	}{Collection: viewCollection(collection), Changed: changed})
}

type collectionView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MemberCount int    `json:"memberCount"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	Revision    int64  `json:"revision"`
}

type collectionMemberView struct {
	Document documentView `json:"document"`
	AddedAt  string       `json:"addedAt"`
}

func viewCollection(collection store.Collection) collectionView {
	return collectionView{
		ID: collection.ID, Name: collection.Name, MemberCount: collection.MemberCount,
		CreatedAt: formatTime(collection.CreatedAt),
		UpdatedAt: formatTime(collection.UpdatedAt), Revision: collection.Revision,
	}
}
