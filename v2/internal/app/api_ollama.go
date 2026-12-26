package app

import (
	"errors"
	"net/http"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type ollamaConfigView struct {
	Version             int64  `json:"version"`
	Endpoint            string `json:"endpoint"`
	Model               string `json:"model"`
	TimeoutMilliseconds int64  `json:"timeoutMilliseconds"`
	Active              bool   `json:"active"`
	CreatedAt           string `json:"createdAt"`
}

func (api *API) ollamaConfiguration(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "读取模型配置的请求无效。")
		return
	}
	config, err := api.rag.service.GetActiveOllamaConfig(request.Context())
	if errors.Is(err, store.ErrOllamaNotConfigured) {
		writeJSON(response, http.StatusOK, struct {
			Configured bool              `json:"configured"`
			Config     *ollamaConfigView `json:"config"`
		}{Configured: false, Config: nil})
		return
	}
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	view := viewOllamaConfig(config)
	writeJSON(response, http.StatusOK, struct {
		Configured bool              `json:"configured"`
		Config     *ollamaConfigView `json:"config"`
	}{Configured: true, Config: &view})
}

func (api *API) configureOllama(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "保存模型配置的请求无效。")
		return
	}
	var body struct {
		ExpectedVersion     *int64 `json:"expectedVersion"`
		Endpoint            string `json:"endpoint"`
		Model               string `json:"model"`
		TimeoutMilliseconds *int64 `json:"timeoutMilliseconds"`
	}
	if err := decodeStrictJSON(request, &body); err != nil || body.ExpectedVersion == nil || *body.ExpectedVersion < 0 || !validOllamaTimeout(body.TimeoutMilliseconds) {
		api.problem(response, request, transport.CodeInvalidArgument, "请填写有效的本机服务地址、模型名称和请求超时，并刷新后重试。")
		return
	}
	config, err := api.rag.service.ConfigureOllama(request.Context(), *body.ExpectedVersion, ollama.Options{
		BaseURL: body.Endpoint, Model: body.Model,
		Timeout: time.Duration(*body.TimeoutMilliseconds) * time.Millisecond,
	})
	if errors.Is(err, store.ErrProviderConfigRevision) && *body.ExpectedVersion < int64(^uint64(0)>>1) {
		// PUT is retry-safe when the first response was lost: the immediately
		// following active version must exactly equal the requested state.
		current, readErr := api.rag.service.GetActiveOllamaConfig(request.Context())
		if readErr == nil && current.Version == *body.ExpectedVersion+1 &&
			current.Endpoint == body.Endpoint && current.Model == body.Model &&
			current.Timeout == time.Duration(*body.TimeoutMilliseconds)*time.Millisecond {
			config, err = current, nil
		}
	}
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Config ollamaConfigView `json:"config"`
	}{Config: viewOllamaConfig(config)})
}

func (api *API) probeOllama(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request) {
		api.problem(response, request, transport.CodeInvalidArgument, "检查模型连接的请求无效。")
		return
	}
	var body struct {
		Endpoint            string `json:"endpoint"`
		Model               string `json:"model"`
		TimeoutMilliseconds *int64 `json:"timeoutMilliseconds"`
	}
	if err := decodeStrictJSON(request, &body); err != nil || !validOllamaTimeout(body.TimeoutMilliseconds) {
		api.problem(response, request, transport.CodeInvalidArgument, "请填写有效的本机服务地址、模型名称和请求超时。")
		return
	}
	models, err := api.rag.service.ProbeOllama(request.Context(), ollama.Options{
		BaseURL: body.Endpoint, Model: body.Model,
		Timeout: time.Duration(*body.TimeoutMilliseconds) * time.Millisecond,
	})
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	if models == nil {
		models = []string{}
	}
	writeJSON(response, http.StatusOK, struct {
		Available bool     `json:"available"`
		Models    []string `json:"models"`
	}{Available: true, Models: models})
}

func validOllamaTimeout(value *int64) bool {
	return value != nil && *value >= 1 && *value <= rag.MaxOllamaTimeout.Milliseconds()
}

func viewOllamaConfig(config store.OllamaConfig) ollamaConfigView {
	return ollamaConfigView{
		Version: config.Version, Endpoint: config.Endpoint, Model: config.Model,
		TimeoutMilliseconds: config.Timeout.Milliseconds(), Active: config.Active,
		CreatedAt: formatTime(config.CreatedAt),
	}
}
