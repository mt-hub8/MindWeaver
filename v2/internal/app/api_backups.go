package app

import (
	"errors"
	"net/http"

	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

func (api *API) createBackup(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "创建备份的请求无效。")
		return
	}
	idempotency, ok := api.idempotencyKey(response, request)
	if !ok {
		return
	}
	var input struct {
		Destination string `json:"destination"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validAbsoluteBackupPath(input.Destination) {
		api.problem(response, request, transport.CodeInvalidArgument, "备份目标必须是已有固定本地盘目录下的新绝对路径。")
		return
	}
	status, err := api.backups.Start(request.Context(), idempotency, input.Destination)
	if err != nil {
		code, detail := classifyBackupControlError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusAccepted, status)
}

func (api *API) backupStatus(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "operationId") {
		api.problem(response, request, transport.CodeInvalidArgument, "读取备份状态的请求无效。")
		return
	}
	operationID, ok := oneQuery(request, "operationId")
	if !ok || !validBackupOperationID(operationID) {
		api.problem(response, request, transport.CodeInvalidArgument, "找不到对应的备份操作，请重新创建备份。")
		return
	}
	status, err := api.backups.Status(operationID)
	if err != nil {
		code, detail := classifyBackupControlError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusOK, status)
}

func (api *API) cancelBackup(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "取消备份的请求无效。")
		return
	}
	var input struct {
		OperationID string `json:"operationId"`
	}
	if err := decodeStrictJSON(request, &input); err != nil || !validBackupOperationID(input.OperationID) {
		api.problem(response, request, transport.CodeInvalidArgument, "找不到要取消的备份操作，请刷新后重试。")
		return
	}
	status, err := api.backups.Cancel(input.OperationID)
	if err != nil {
		code, detail := classifyBackupControlError(err)
		api.problem(response, request, code, detail)
		return
	}
	writeJSON(response, http.StatusAccepted, status)
}

func classifyBackupControlError(err error) (transport.ErrorCode, string) {
	switch {
	case errors.Is(err, errBackupDestinationInvalid):
		return transport.CodeInvalidArgument, "备份目标必须是已有固定本地盘目录下的新绝对路径。"
	case errors.Is(err, errBackupIdempotencyConflict):
		return transport.CodeConflict, "相同备份操作已用于另一个目标，请重新提交。"
	case errors.Is(err, errBackupBusy):
		return transport.CodeConflict, "当前已有一个备份正在运行。"
	case errors.Is(err, errBackupNotFound):
		return transport.CodeNotFound, "备份操作不存在或状态已过期，请重新创建备份。"
	case errors.Is(err, errBackupQuiescing):
		return transport.CodeServiceUnavailable, "应用正在安全关闭，不能接受新的备份。"
	case errors.Is(err, errBackupHistoryFull):
		return transport.CodeResourceLimit, "本次运行已达到备份操作历史上限；请重启应用后再试。"
	default:
		return transport.CodeInternal, "本地备份控制失败；可以在诊断面板检查运行状态。"
	}
}
