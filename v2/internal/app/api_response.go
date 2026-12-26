package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	"github.com/mt-hub8/MindWeaver/v2/internal/ingest"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	"github.com/mt-hub8/MindWeaver/v2/internal/openaicompat"
	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
)

func formatTime(value time.Time) string {
	return value.Format("2006-01-02T15:04:05.000000Z07:00")
}

func (api *API) problem(response http.ResponseWriter, request *http.Request, code transport.ErrorCode, detail string) {
	id := assistantRequestID(request.Context())
	if id == "" {
		id = newRequestID()
	}
	problem := transport.NewProblem(code, detail, id)
	problem.Instance = request.URL.Path
	localhttp.WriteProblem(response, problem)
}

func (api *API) serviceError(response http.ResponseWriter, request *http.Request, err error) {
	code, detail := classifyError(err)
	api.problem(response, request, code, detail)
}

func classifyError(err error) (transport.ErrorCode, string) {
	var maxBody *http.MaxBytesError
	switch {
	case errors.Is(err, store.ErrInvalidContext):
		return transport.CodeInvalidArgument, "请检查记忆名称、会话名称、文本长度和版本信息。"
	case errors.Is(err, store.ErrNotFound):
		return transport.CodeNotFound, "请求的本地资源不存在。"
	case errors.Is(err, store.ErrIdempotencyConflict):
		return transport.CodeConflict, "相同操作已用于不同内容，请刷新后重新提交。"
	case errors.Is(err, store.ErrRevisionConflict):
		return transport.CodeConflict, "内容已被其他操作更新，请刷新后重试。"
	case errors.Is(err, store.ErrConversationIdempotency), errors.Is(err, store.ErrAskIdempotency):
		return transport.CodeConflict, "相同操作已用于另一项问答，请刷新后重新提交。"
	case errors.Is(err, store.ErrConversationRevision):
		return transport.CodeConflict, "会话已被其他操作更新，请刷新历史后重试。"
	case errors.Is(err, store.ErrConversationBusy):
		return transport.CodeConflict, "会话仍有回答正在生成，请等待完成后再继续提问或删除。"
	case errors.Is(err, store.ErrProviderConfigRevision):
		return transport.CodeConflict, "模型配置已被更新，请刷新后重试。"
	case errors.Is(err, store.ErrOllamaNotConfigured):
		return transport.CodeConflict, "尚未配置本地 Ollama 模型；其它工作台功能仍可使用。"
	case errors.Is(err, store.ErrHistoryCursorInvalid):
		return transport.CodeInvalidArgument, "无法继续加载这段历史，请刷新后重试。"
	case errors.Is(err, store.ErrHistoryItemTooLarge):
		return transport.CodeResourceLimit, "单条历史记录超过安全响应上限。"
	case errors.Is(err, rag.ErrQuestionTooShort), errors.Is(err, ollama.ErrInvalidConfig), errors.Is(err, ollama.ErrInvalidRequest),
		errors.Is(err, openaicompat.ErrInvalidConfig), errors.Is(err, openaicompat.ErrInvalidRequest):
		return transport.CodeInvalidArgument, "模型或问答请求无效，请检查输入。"
	case errors.Is(err, errAskQuiescing):
		return transport.CodeServiceUnavailable, "应用正在安全关闭，暂时不能提交新问题。"
	case errors.Is(err, ollama.ErrUnavailable), errors.Is(err, ollama.ErrOutcomeUncertain), errors.Is(err, ollama.ErrProtocol), errors.Is(err, ollama.ErrResponseTooLarge), errors.Is(err, ollama.ErrRequestTooLarge),
		errors.Is(err, openaicompat.ErrUnavailable), errors.Is(err, openaicompat.ErrProtocol), errors.Is(err, openaicompat.ErrResponseTooLarge):
		return transport.CodeServiceUnavailable, "本地模型不可用或返回了无效响应。"
	case errors.Is(err, store.ErrCollectionNameConflict):
		return transport.CodeConflict, "同名资料集已经存在。"
	case errors.Is(err, store.ErrLifecycleConflict):
		return transport.CodeConflict, "资料当前状态不允许该操作，请刷新后重试。"
	case errors.Is(err, store.ErrIngestionRetryConflict):
		return transport.CodeConflict, "当前导入状态不能重试，请刷新资料状态。"
	case errors.Is(err, store.ErrPurgeBlockedByAnswers):
		return transport.CodeConflict, "已保存回答仍引用该资料，请先处理相关会话。"
	case errors.Is(err, store.ErrQueryTooShort), errors.Is(err, ingest.ErrUnsupportedFormat):
		return transport.CodeInvalidArgument, "请求参数无效。"
	case store.IsRetryableContention(err):
		return transport.CodeServiceUnavailable, "本地数据库暂时繁忙；请稍后按原请求重试。"
	case errors.Is(err, workbench.ErrPDFUnavailable):
		return transport.CodeServiceUnavailable, "PDF 隔离解析器当前不可用；TXT 和 Markdown 仍可正常使用。"
	case errors.Is(err, ingest.ErrChunkLimit):
		return transport.CodeResourceLimit, "源文本无法在安全分块上限内处理。"
	case errors.Is(err, blob.ErrTooLarge), errors.Is(err, ingest.ErrSourceTooLarge), errors.As(err, &maxBody):
		return transport.CodeResourceLimit, "上传内容超过 4 MiB 限制。"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return transport.CodeServiceUnavailable, "操作已取消或超时，请确认状态后重试。"
	default:
		return transport.CodeInternal, "本地操作失败；可以在诊断面板检查运行状态。"
	}
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(response, "encode failed", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.WriteHeader(status)
	_, _ = response.Write(append(body, '\n'))
}

func writeEncodedJSON(response http.ResponseWriter, status int, body []byte) {
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.WriteHeader(status)
	_, _ = response.Write(body)
}

func newRequestID() string {
	var random [16]byte
	if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
		return "request-id-unavailable"
	}
	return hex.EncodeToString(random[:])
}
