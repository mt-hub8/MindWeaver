package app

import (
	"net/http"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
)

type documentView struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	MediaType            string `json:"mediaType"`
	Status               string `json:"status"`
	ActiveRevisionID     string `json:"activeRevisionId,omitempty"`
	IngestionJobID       string `json:"ingestionJobId,omitempty"`
	IngestionStatus      string `json:"ingestionStatus,omitempty"`
	IngestionErrorCode   string `json:"ingestionErrorCode,omitempty"`
	IngestionAttempt     int    `json:"ingestionAttempt"`
	IngestionMaxAttempts int    `json:"ingestionMaxAttempts"`
	CreatedAt            string `json:"createdAt"`
	UpdatedAt            string `json:"updatedAt"`
	Revision             int64  `json:"revision"`
}

func (api *API) upload(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "添加资料的请求无效。")
		return
	}
	if !exactMediaType(request.Header, "application/octet-stream") || request.Header.Get("Content-Encoding") != "" {
		api.problem(response, request, transport.CodeInvalidArgument, "文件上传格式无效，请重新选择文件。")
		return
	}
	idempotency, ok := api.idempotencyKey(response, request)
	if !ok {
		return
	}
	title, ok := decodedTextHeader(request.Header, "X-MindWeaver-Title-B64", maxHeaderText)
	if !ok || !validDisplay(title, maxHeaderText) {
		api.problem(response, request, transport.CodeInvalidArgument, "资料标题必须是 1 到 1024 字节的有效文本。")
		return
	}
	filename, ok := decodedTextHeader(request.Header, "X-MindWeaver-Filename-B64", maxHeaderText)
	if !ok || !validFilename(filename) {
		api.problem(response, request, transport.CodeInvalidArgument, "文件名必须是普通的 TXT、Markdown 或 PDF 文件名。")
		return
	}
	result, err := api.service.Upload(request.Context(), workbench.UploadRequest{
		IdempotencyKey: idempotency,
		Title:          title,
		Filename:       filename,
		Source:         request.Body,
	})
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	api.worker.Wake()
	status := http.StatusOK
	if result.Created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, struct {
		DocumentID string `json:"documentId"`
		RevisionID string `json:"revisionId"`
		JobID      string `json:"jobId"`
		Created    bool   `json:"created"`
	}{result.DocumentID, result.RevisionID, result.JobID, result.Created})
}

func (api *API) documents(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "limit", "cursor") {
		api.problem(response, request, transport.CodeInvalidArgument, "资料列表请求无效，请刷新后重试。")
		return
	}
	limit, err := queryLimit(request, 50)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "每次加载资料的数量无效，请刷新后重试。")
		return
	}
	var after *store.DocumentCursor
	if raw, exists := optionalQuery(request, "cursor"); exists {
		stamp, id, err := decodeAPICursor(raw, documentCursorKind, "")
		if err != nil {
			api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载资料，请刷新后重试。")
			return
		}
		after = &store.DocumentCursor{CreatedAt: stamp, ID: id}
	}
	page, err := api.service.ListDocumentsPage(request.Context(), limit, after)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	items := make([]documentView, 0, len(page.Documents))
	for _, item := range page.Documents {
		items = append(items, viewDocument(item))
	}
	var nextCursor string
	if page.Next != nil {
		nextCursor, err = encodeAPICursor(documentCursorKind, "", page.Next.CreatedAt, page.Next.ID)
		if err != nil {
			api.problem(response, request, transport.CodeInternal, "暂时无法继续加载资料。")
			return
		}
	}
	writeJSON(response, http.StatusOK, struct {
		Documents  []documentView `json:"documents"`
		NextCursor string         `json:"nextCursor,omitempty"`
	}{Documents: items, NextCursor: nextCursor})
}

func (api *API) job(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "id") {
		api.problem(response, request, transport.CodeInvalidArgument, "读取导入状态的请求无效。")
		return
	}
	id, ok := oneQuery(request, "id")
	if !ok || !validIdentifier(id) {
		api.problem(response, request, transport.CodeInvalidArgument, "找不到对应的导入任务，请刷新资料列表。")
		return
	}
	job, err := api.service.GetJob(request.Context(), id)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Job jobView `json:"job"`
	}{Job: viewJob(job)})
}

func (api *API) cancelJob(response http.ResponseWriter, request *http.Request) {
	var input struct {
		ID string `json:"id"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.ID) {
		api.problem(response, request, transport.CodeInvalidArgument, "无法取消这次导入，请刷新资料列表后重试。")
		return
	}
	if err := api.service.CancelJob(request.Context(), input.ID); err != nil {
		api.serviceError(response, request, err)
		return
	}
	// SQLite is authoritative: only propagate the in-process latency hint after
	// the cancellation request is durable. A claim which has not registered its
	// child context yet observes the same flag in ingestionWorker.runClaimed.
	if api.worker != nil {
		api.worker.CancelActive(input.ID)
	}
	response.WriteHeader(http.StatusNoContent)
}

func (api *API) retryDocumentIngestion(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "重试导入的请求无效。")
		return
	}
	var input struct {
		DocumentID       string `json:"documentId"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validIdentifier(input.DocumentID) || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		api.problem(response, request, transport.CodeInvalidArgument, "请选择可重试的资料，刷新列表后再试。")
		return
	}
	document, changed, err := api.service.RetryDocumentIngestion(request.Context(), input.DocumentID, *input.ExpectedRevision)
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	api.worker.Wake()
	writeJSON(response, http.StatusOK, struct {
		Document documentView `json:"document"`
		Changed  bool         `json:"changed"`
	}{Document: viewDocument(document), Changed: changed})
}

type jobView struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	Attempt         int    `json:"attempt"`
	MaxAttempts     int    `json:"maxAttempts"`
	CancelRequested bool   `json:"cancelRequested"`
	ErrorCode       string `json:"errorCode,omitempty"`
	UpdatedAt       string `json:"updatedAt"`
}

func viewDocument(document store.Document) documentView {
	return documentView{
		ID: document.ID, Title: document.Title, MediaType: document.MediaType, Status: document.Status,
		ActiveRevisionID: document.ActiveRevisionID, IngestionJobID: document.IngestionJobID,
		IngestionStatus: string(document.IngestionStatus), IngestionErrorCode: document.IngestionErrorCode,
		IngestionAttempt: document.IngestionAttempt, IngestionMaxAttempts: document.IngestionMaxAttempts,
		CreatedAt: formatTime(document.CreatedAt), UpdatedAt: formatTime(document.UpdatedAt), Revision: document.Revision,
	}
}

func viewJob(job store.Job) jobView {
	return jobView{
		ID: job.ID, Kind: job.Kind, Status: string(job.Status), Attempt: job.Attempt,
		MaxAttempts: job.MaxAttempts, CancelRequested: job.CancelRequested,
		ErrorCode: job.ErrorCode, UpdatedAt: job.UpdatedAt.Format("2006-01-02T15:04:05.000000Z07:00"),
	}
}
