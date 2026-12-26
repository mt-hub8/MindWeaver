package app

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

// An omitted optional field can select a default. An explicit null cannot.
// HTTP and MCP use the same closed object types and validation rules.
func decodeProject(data []byte, target any) bool {
	if decodeJSONValue(data, target) != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return false
	}
	for name, value := range fields {
		if string(value) == "null" || (name == "maxChars" && string(value) == "0") || (name == "session" && string(value) == `""`) {
			return false
		}
	}
	return true
}

// All project payloads, including search terms and session names, stay out
// of URLs. The normal local session and CSRF gate applies before dispatch.
func projectRequest[In, Out any](api *API, w http.ResponseWriter, r *http.Request, run func(context.Context, In) (Out, error)) {
	var in In
	data, err := readJSONBody(r, 128<<10)
	if err != nil || !noUnexpectedQuery(r) || !decodeProject(data, &in) {
		api.problem(w, r, transport.CodeInvalidArgument, "上下文请求格式无效。")
		return
	}
	if api.project.DB == nil {
		api.problem(w, r, transport.CodeServiceUnavailable, "项目上下文暂不可用。")
		return
	}
	out, err := run(r.Context(), in)
	if err != nil {
		code, detail := classifyError(err)
		api.problem(w, r, code, detail)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (api *API) listContexts(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.List)
}

func (api *API) saveContext(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Save)
}

func (api *API) forgetContext(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Forget)
}

func (api *API) recallContext(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Recall)
}

func (api *API) listContextSessions(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Sessions)
}

func (api *API) clearContextSession(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Clear)
}

func (api *API) contextHistory(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.History)
}

func (api *API) appendContextTurn(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Append)
}

func (api *API) contextChat(w http.ResponseWriter, r *http.Request) {
	projectRequest(api, w, r, api.project.Chat)
}
