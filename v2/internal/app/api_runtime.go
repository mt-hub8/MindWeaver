package app

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
	"github.com/mt-hub8/MindWeaver/v2/platform/version"
)

func (api *API) runtime(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "读取运行状态的请求无效。")
		return
	}
	modelStatus := api.modelStatus(request.Context())
	// The compiled backup backend supports creation only on Windows. Report
	// server capability, not the operating system claimed by a browser's UA.
	backupAvailable := runtime.GOOS == "windows" && api.backups != nil
	writeJSON(response, http.StatusOK, struct {
		Version         string `json:"version"`
		State           string `json:"state"`
		ModelStatus     string `json:"modelStatus"`
		PDFAvailable    bool   `json:"pdfAvailable"`
		BackupAvailable bool   `json:"backupAvailable"`
		ConfigCreated   bool   `json:"configCreated"`
	}{Version: version.String(), State: "ready", ModelStatus: modelStatus, PDFAvailable: api.pdfReady,
		BackupAvailable: backupAvailable, ConfigCreated: api.startup.ConfigCreated})
}

func (api *API) diagnostics(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "读取诊断状态的请求无效。")
		return
	}
	writeJSON(response, http.StatusOK, struct {
		VaultStatus              string `json:"vaultStatus"`
		DatabaseStatus           string `json:"databaseStatus"`
		WorkerStatus             string `json:"workerStatus"`
		ModelStatus              string `json:"modelStatus"`
		PDFAvailable             bool   `json:"pdfAvailable"`
		RecoveredJobs            int64  `json:"recoveredJobs"`
		CleanedStagingFiles      int    `json:"cleanedStagingFiles"`
		SweptBlobCandidates      int    `json:"sweptBlobCandidates"`
		ReconciledPendingAnswers int64  `json:"reconciledPendingAnswers"`
	}{
		VaultStatus: "locked_by_this_process", DatabaseStatus: "ready",
		WorkerStatus: api.worker.Status(), ModelStatus: api.modelStatus(request.Context()),
		PDFAvailable:  api.pdfReady,
		RecoveredJobs: api.startup.RecoveredJobs, CleanedStagingFiles: api.startup.CleanedStagingFiles,
		SweptBlobCandidates:      api.startup.SweptBlobCandidates,
		ReconciledPendingAnswers: api.startup.ReconciledPendingAnswers,
	})
}

func (api *API) modelStatus(ctx context.Context) string {
	config, err := api.rag.service.GetActiveOllamaConfig(ctx)
	switch {
	case err == nil && config.Timeout >= time.Millisecond && config.Timeout <= rag.MaxOllamaTimeout:
		return "configured"
	case err == nil:
		return "invalid"
	case errors.Is(err, store.ErrOllamaNotConfigured):
		return "unconfigured"
	default:
		return "unavailable"
	}
}
