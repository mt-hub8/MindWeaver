package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
)

const initializeMCP = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
const saveMCP = `{"jsonrpc":"2.0","id":"save","method":"tools/call","params":{"name":"context_save","arguments":{"name":"中文","kind":"decision","text":"仅本机共享","pinned":false,"expectedRevision":0}}}`
const listMCP = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
const recallMCP = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"context_recall","arguments":{"query":"共享"}}}`

type rpcResult struct {
	ID    any `json:"id"`
	Error *struct {
		Code int `json:"code"`
	} `json:"error"`
	Result struct {
		Tools      []mcpTool `json:"tools"`
		Protocol   string    `json:"protocolVersion"`
		ResultType string    `json:"resultType"`
		TTL        *int      `json:"ttlMs"`
		CacheScope string    `json:"cacheScope"`
		IsError    bool      `json:"isError"`
		Content    []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
}

func exchangeMCP(t *testing.T, opts MCPOptions, lines ...string) []rpcResult {
	t.Helper()
	var stdout bytes.Buffer
	if err := ServeMCP(t.Context(), opts, strings.NewReader(strings.Join(lines, "\n")+"\n"), &stdout); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(stdout.Bytes(), []byte("\n")) {
		t.Fatal("unterminated reply")
	}
	var out []rpcResult
	for line := range strings.SplitSeq(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		var item rpcResult
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatal("non-protocol output", line)
		}
		out = append(out, item)
	}
	return out
}

func TestMCPHandshakeDiscoveryAndReadOnlyReopen(t *testing.T) {
	root := t.TempDir()
	opts := MCPOptions{Directory: filepath.Join(root, "first")}
	answers := exchangeMCP(t, opts, initializeMCP, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, listMCP, saveMCP)
	if len(answers) != 3 || answers[0].Result.Protocol != "2025-11-25" || len(answers[1].Result.Tools) != 9 || answers[2].ID != "save" || answers[2].Result.IsError || answers[2].Error != nil {
		t.Fatal(answers)
	}
	opts.ReadOnly = true
	answers = exchangeMCP(t, opts, initializeMCP, listMCP, saveMCP, recallMCP)
	if len(answers[1].Result.Tools) != 5 || answers[2].Error == nil || !strings.Contains(answers[3].Result.Content[0].Text, "仅本机共享") {
		t.Fatal(answers)
	}
	for _, tool := range answers[1].Result.Tools {
		if tool.Annotations["readOnlyHint"] != true {
			t.Fatal(tool.Name)
		}
	}
	opts.Directory = filepath.Join(root, "other")
	if rows := exchangeMCP(t, opts, initializeMCP, recallMCP); strings.Contains(rows[1].Result.Content[0].Text, "仅本机共享") {
		t.Fatal("project leak")
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	discover := `{"jsonrpc":"2.0","method":"server/discover","params":{` + meta + `},"id":"client"}`
	answers = exchangeMCP(t, opts, discover, strings.Replace(discover, "server/discover", "tools/list", 1), strings.Replace(discover, "2026-07-28", "2099-03-03", 1))
	for _, answer := range answers[:2] {
		if answer.Result.TTL == nil || answer.Result.CacheScope != "private" || answer.Result.ResultType != "complete" {
			t.Fatalf("incomplete discovery for Codex: %#v", answer)
		}
	}
	if answers[2].Error == nil || answers[2].Error.Code != -32022 {
		t.Fatal(answers)
	}
}

func TestMCPValidationDoesNotWidenAccess(t *testing.T) {
	opts := MCPOptions{Directory: t.TempDir()}
	rows := exchangeMCP(t, opts, "{", listMCP, initializeMCP,
		strings.Replace(saveMCP, `"name":"中文"`, `"name":"中文","name":"x"`, 1),
		strings.Replace(saveMCP, `"pinned":false`, `"pinned":false,"path":"/elsewhere"`, 1),
		strings.Replace(saveMCP, `"expectedRevision":0`, `"expectedRevision":null`, 1),
		strings.Replace(saveMCP, `"pinned":false`, `"Pinned":false`, 1), recallMCP)
	if rows[0].Error.Code != -32700 || rows[1].Error == nil || rows[3].Error == nil || !rows[4].Result.IsError || !rows[5].Result.IsError || !rows[6].Result.IsError || strings.Contains(rows[7].Result.Content[0].Text, "仅本机共享") {
		t.Fatal(rows)
	}
	for _, invalid := range []MCPOptions{{Directory: "relative"}, {Directory: opts.Directory, Model: "m", Endpoint: "https://example.com"}, {Directory: opts.Directory, ReadOnly: true, Model: "m"}} {
		if err := ServeMCP(t.Context(), invalid, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatal("unsafe options accepted")
		}
	}
}

func TestMCPOptionalChatUsesOneLocalModelAndPersistsCompleteTurns(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string                           `json:"model"`
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.URL.Path != "/api/chat" || in.Model != "test" ||
			len(in.Messages) != 2 || in.Messages[0].Role != "system" || !strings.Contains(in.Messages[0].Content, "仅本机共享") ||
			in.Messages[1].Content != "如何共享" {
			t.Error("missing local recall or model binding")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"done":true,"message":{"role":"assistant","content":"仅本机共享。"}}`))
	})
	model := httptest.NewServer(handler)
	defer model.Close()
	opts := MCPOptions{Directory: t.TempDir(), Model: "test", Endpoint: model.URL}
	chat := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"context_chat","arguments":{"session":"demo","question":"如何共享","expectedTurn":0}}}`
	rows := exchangeMCP(t, opts, initializeMCP, listMCP, saveMCP, chat)
	if len(rows[1].Result.Tools) != 10 || rows[3].Result.IsError || !strings.Contains(rows[3].Result.Content[0].Text, `"recalled":["中文"]`) {
		t.Fatal(rows)
	}
	history := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"context_history","arguments":{"session":"demo"}}}`
	rows = exchangeMCP(t, MCPOptions{Directory: opts.Directory, ReadOnly: true}, initializeMCP, history)
	if !strings.Contains(rows[1].Result.Content[0].Text, `"reply":"仅本机共享。"`) {
		t.Fatal(rows)
	}
}

func TestContextHTTPAndMCPShareOnlyTheirProject(t *testing.T) {
	root := t.TempDir()
	opts := Options{ConfigPath: filepath.Join(root, "config.json"), ContextDir: filepath.Join(root, "local-project")}
	application := startTestApp(t, opts)
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	send := func(method, path, body string, want int) string {
		t.Helper()
		req := appJSONRequest(t, application, session, "/api/v1/contexts"+path, body)
		req.Method = method
		res := do(t, client, req)
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, res.body)
		}
		return string(res.body)
	}
	req := appJSONRequest(t, application, session, "/api/v1/contexts/list", "{}")
	req.Header.Del(localhttp.CSRFHeader)
	if res := do(t, client, req); res.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF status %d", res.StatusCode)
	}
	mcp := MCPOptions{Directory: opts.ContextDir}
	exchangeMCP(t, mcp, initializeMCP, saveMCP)
	if !strings.Contains(send("POST", "/list", "{}", 200), "仅本机共享") {
		t.Fatal("browser did not observe MCP write")
	}
	send("POST", "/list", `{"project":"other"}`, 400)
	send("PUT", "", `{"name":"中文","kind":"note","text":"更新共享","pinned":true,"expectedRevision":0}`, 409)
	send("PUT", "", `{"name":"中文","kind":"note","text":"更新共享","pinned":true,"expectedRevision":1}`, 200)
	if rows := exchangeMCP(t, mcp, initializeMCP, recallMCP); !strings.Contains(rows[1].Result.Content[0].Text, "更新共享") {
		t.Fatal("MCP did not observe browser write")
	}
	send("POST", "/turns", `{"session":"test","expectedTurn":0,"question":"q","reply":"a"}`, 200)
	send("POST", "/chat", `{"session":"test","expectedTurn":1,"question":"followup"}`, 409)
	if !strings.Contains(send("POST", "/recall", `{"session":"test"}`, 200), `"lastTurn":1`) {
		t.Fatal("missing recent pair")
	}
	send("DELETE", "/sessions", `{"session":"test","expectedTurn":1}`, 200)
	send("DELETE", "", `{"name":"中文","expectedRevision":2}`, 200)
	if !strings.Contains(send("POST", "/list", "{}", 200), `"entries":[]`) {
		t.Fatal("not deleted")
	}
}
