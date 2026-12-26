package app

import (
	"context"
	"errors"
	"net/http"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type documentMutationInput struct {
	DocumentID       string `json:"documentId"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

func (api *API) trashDocument(response http.ResponseWriter, request *http.Request) {
	api.changeDocument(response, request, lifecycleAPI.TrashExpected)
}

func (api *API) restoreDocument(response http.ResponseWriter, request *http.Request) {
	api.changeDocument(response, request, lifecycleAPI.RestoreExpected)
}

func (api *API) changeDocument(response http.ResponseWriter, request *http.Request,
	change func(lifecycleAPI, context.Context, string, int64) (store.DocumentLifecycle, error),
) {
	input, ok := api.decodeDocumentMutation(response, request)
	if !ok {
		return
	}
	state, err := change(api.lifecycle, request.Context(), input.DocumentID, input.ExpectedRevision)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Document lifecycleView `json:"document"`
	}{Document: viewLifecycle(state)})
}

func (api *API) purgeDocument(response http.ResponseWriter, request *http.Request) {
	input, ok := api.decodeDocumentMutation(response, request)
	if !ok {
		return
	}
	result, err := api.lifecycle.PurgeExpected(request.Context(), input.DocumentID, input.ExpectedRevision)
	if err != nil && !result.DatabaseDeleted {
		api.serviceError(response, request, err)
		return
	}
	state := "complete"
	status := http.StatusOK
	if !result.Complete {
		state = "pending"
		if err != nil {
			state = "failed"
		}
		status = http.StatusAccepted
	}
	writeJSON(response, status, purgeResultView{
		DocumentID: result.DocumentID, State: state,
		DatabaseDeleted: result.DatabaseDeleted, Complete: result.Complete,
		AllCandidateObjectsRemoved: result.AllCandidateObjectsRemoved,
		DeletedBlobCount:           len(result.DeletedBlobIDs), RetainedSharedCount: len(result.RetainedSharedIDs),
		PendingBlobCount: len(result.PendingBlobIDs), DeletedJobCount: len(result.DeletedJobIDs),
	})
}

func (api *API) purgeStatus(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "id") {
		api.problem(response, request, transport.CodeInvalidArgument, "清理状态查询包含未知参数。")
		return
	}
	id, ok := oneQuery(request, "id")
	if !ok || !validIdentifier(id) {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择正在清理的资料。")
		return
	}
	status, err := api.lifecycle.PurgeStatus(request.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		api.problem(response, request, transport.CodeNotFound, "该资料当前没有进行中的清理；这不代表永久删除已经成功。")
		return
	}
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, viewPurgeStatus(status))
}

func (api *API) purges(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "清理列表请求无效，请刷新后重试。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载清理项的数量无效，请刷新后重试。")
		return
	}
	var after *store.DocumentPurgeCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, err := decodeAPICursor(raw, purgeCursorKind, "")
		if err != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载清理项，请刷新后重试。")
			return
		}
		after = &store.DocumentPurgeCursor{RequestedAt: stamp, DocumentID: id}
	}
	page, err := api.lifecycle.ListPurges(request.Context(), limit, after)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	items := make([]purgeStatusView, 0, len(page.Purges))
	for _, item := range page.Purges {
		items = append(items, purgeStatusView{
			DocumentID: item.DocumentID, Status: item.Status, LastErrorCode: item.LastErrorCode,
			RemainingBlobCount: item.RemainingBlobCount,
			RequestedAt:        formatTime(item.RequestedAt), UpdatedAt: formatTime(item.UpdatedAt),
		})
	}
	var nextCursor string
	if page.Next != nil {
		nextCursor, err = encodeAPICursor(purgeCursorKind, "", page.Next.RequestedAt, page.Next.DocumentID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载清理项。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Purges     []purgeStatusView `json:"purges"`
		NextCursor string            `json:"nextCursor,omitempty"`
	}{Purges: items, NextCursor: nextCursor})
}

func (api *API) decodeDocumentMutation(response http.ResponseWriter, request *http.Request) (documentMutationInput, bool) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "更新资料状态的请求无效。")
		return documentMutationInput{}, false
	}
	var wire struct {
		DocumentID       string `json:"documentId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &wire); err != nil || !validIdentifier(wire.DocumentID) || wire.ExpectedRevision == nil || *wire.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择有效的资料，刷新列表后再试。")
		return documentMutationInput{}, false
	}
	return documentMutationInput{DocumentID: wire.DocumentID, ExpectedRevision: *wire.ExpectedRevision}, true
}

type lifecycleView struct {
	DocumentID       string  `json:"documentId"`
	Status           string  `json:"status"`
	Revision         int64   `json:"revision"`
	TrashedAt        *string `json:"trashedAt,omitempty"`
	PurgeRequestedAt *string `json:"purgeRequestedAt,omitempty"`
}

type purgeResultView struct {
	DocumentID                 string `json:"documentId"`
	State                      string `json:"state"`
	DatabaseDeleted            bool   `json:"databaseDeleted"`
	Complete                   bool   `json:"complete"`
	AllCandidateObjectsRemoved bool   `json:"allCandidateObjectsRemoved"`
	DeletedBlobCount           int    `json:"deletedBlobCount"`
	RetainedSharedCount        int    `json:"retainedSharedCount"`
	PendingBlobCount           int    `json:"pendingBlobCount"`
	DeletedJobCount            int    `json:"deletedJobCount"`
}

type purgeStatusView struct {
	DocumentID         string `json:"documentId"`
	Status             string `json:"status"`
	LastErrorCode      string `json:"lastErrorCode,omitempty"`
	RemainingBlobCount int    `json:"remainingBlobCount"`
	RequestedAt        string `json:"requestedAt"`
	UpdatedAt          string `json:"updatedAt"`
}

func viewLifecycle(state store.DocumentLifecycle) lifecycleView {
	view := lifecycleView{DocumentID: state.DocumentID, Status: state.Status, Revision: state.Revision}
	if state.TrashedAt != nil {
		value := formatTime(*state.TrashedAt)
		view.TrashedAt = &value
	}
	if state.PurgeRequestedAt != nil {
		value := formatTime(*state.PurgeRequestedAt)
		view.PurgeRequestedAt = &value
	}
	return view
}

func viewPurgeStatus(status store.DocumentPurgeStatus) purgeStatusView {
	return purgeStatusView{
		DocumentID: status.DocumentID, Status: status.Status, LastErrorCode: status.LastErrorCode,
		RemainingBlobCount: len(status.RemainingBlobIDs),
		RequestedAt:        formatTime(status.RequestedAt), UpdatedAt: formatTime(status.UpdatedAt),
	}
}
