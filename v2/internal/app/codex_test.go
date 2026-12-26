package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/handoff"
)

func hookFixture(t *testing.T) (CodexOptions, string) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "Mac's 项目 $HOME")
	if err := os.MkdirAll(filepath.Join(project, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	return CodexOptions{Project: project, Directory: filepath.Join(root, "memory")}, filepath.Join(project, ".codex", hookFile)
}

func TestConfigureCodexPreservesOtherHooksAndTrust(t *testing.T) {
	opts, file := hookFixture(t)
	original := []byte(`{"custom":9876543210987654321,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"local --check"}]}],"PreToolUse":[{"matcher":"Shell","hooks":[]}]}}`)
	if err := os.WriteFile(file, original, 0600); err != nil {
		t.Fatal(err)
	}
	read := func() []byte {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	configure := func(action string) string {
		t.Helper()
		out, err := ConfigureCodex(opts, action)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if !strings.Contains(configure("status"), "未安装") || !bytes.Equal(read(), original) {
		t.Fatal("status changed config")
	}
	configure("install")
	first := read()
	if bytes.Count(first, []byte(hookMarker)) != 4 || !bytes.Contains(first, []byte("local --check")) {
		t.Fatal("lost or duplicated hooks")
	}
	configure("install")
	if !bytes.Equal(first, read()) || !strings.Contains(configure("status"), "4/4") {
		t.Fatal("installation not idempotent")
	}
	other := opts
	other.Directory = filepath.Join(filepath.Dir(opts.Directory), "another")
	if _, err := ConfigureCodex(other, "install"); err == nil || !bytes.Equal(read(), first) {
		t.Fatal("different target overwrote configuration")
	}
	if _, err := os.Stat(filepath.Join(opts.Project, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatal("changed project trust/config")
	}
	configure("uninstall")
	configure("uninstall")
	var want, got object
	if json.Unmarshal(original, &want) != nil || json.Unmarshal(read(), &got) != nil || !reflect.DeepEqual(want, got) || !bytes.Contains(read(), []byte("9876543210987654321")) {
		t.Fatal("unrelated settings lost")
	}
}

func TestConfigureCodexRejectsConflictingAndLinkedFiles(t *testing.T) {
	opts, file := hookFixture(t)
	for _, text := range []string{"", "null", "{", `{"hooks":[] }`, `{"hooks":{"Stop":{}}}`, `{"hooks":{},"hooks":{}}`,
		`{"hooks":{"Stop":[{"hooks":[{"command":"other codex hook -project '/other'"}]}]}}`} {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ConfigureCodex(opts, "install"); err == nil {
			t.Fatal("accepted invalid config", text)
		}
		b, err := os.ReadFile(file)
		if err != nil || string(b) != text {
			t.Fatal("invalid config changed", err)
		}
	}
	other := filepath.Join(t.TempDir(), "outside")
	if err := os.Rename(file, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, file); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigureCodex(opts, "install"); err == nil {
		t.Fatal("followed linked file")
	}
	if err := os.Rename(filepath.Dir(file), filepath.Dir(file)+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(other), filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigureCodex(opts, "install"); err == nil {
		t.Fatal("followed linked directory")
	}
}

func TestCodexHookScopeProtocolAndReadOnlyMCP(t *testing.T) {
	opts, _ := hookFixture(t)
	child := filepath.Join(opts.Project, "v2")
	nested := filepath.Join(child, "another")
	if err := os.MkdirAll(filepath.Join(nested, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(child, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	run := func(raw string) handoff.Output {
		t.Helper()
		var reply bytes.Buffer
		if err := RunCodexHook(t.Context(), opts, strings.NewReader(raw), &reply); err != nil {
			t.Fatal(err)
		}
		var out handoff.Output
		if err := json.Unmarshal(reply.Bytes(), &out); err != nil || strings.Contains(reply.String(), opts.Project) || strings.Contains(reply.String(), "PRIVATE") {
			t.Fatal("unsafe hook reply", err)
		}
		return out
	}
	for _, bad := range []string{"PRIVATE", `{"cwd":"a","cwd":"b"}`, `{"session_id":"x","SESSION_ID":"y"}`, strings.Repeat("x", maxHookBytes+1)} {
		if run(bad).Message == "" {
			t.Fatal("expected non-blocking warning")
		}
	}
	input := object{"cwd": child, "session_id": "abc", "turn_id": "t", "hook_event_name": "UserPromptSubmit", "prompt": "新任务：目标",
		"transcript_path": filepath.Join(outside, "PRIVATE"), "future_field": true}
	event := func() handoff.Output {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return run(string(raw))
	}
	for _, cwd := range []string{outside, nested, link, ".", "/"} {
		input["cwd"] = cwd
		if event() != (handoff.Output{}) {
			t.Fatal("unexpected cross-project output")
		}
	}
	if _, err := os.Stat(opts.Directory); !os.IsNotExist(err) {
		t.Fatal("cross-project hook opened memory")
	}
	input["cwd"] = child
	if event().Context == nil {
		t.Fatal("subdirectory was not recognized")
	}
	input["hook_event_name"] = "Stop"
	input["last_assistant_message"] = "进展 测试\n下一步 核对来源"
	if event() != (handoff.Output{}) {
		t.Fatal("Stop failed")
	}
	mcp := MCPOptions{Directory: opts.Directory, ReadOnly: true}
	resp := exchangeMCP(t, mcp, initializeMCP, listMCP,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"handoff_resume","arguments":{"task":"目标"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"context_list","arguments":{"kind":"handoff"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"context_list","arguments":{"kind":"invalid"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"handoff_resume","arguments":{"directory":"other"}}}`)
	readonly := false
	for _, tool := range resp[1].Result.Tools {
		if tool.Name == "handoff_resume" && tool.Annotations["readOnlyHint"] == true {
			readonly = true
		}
	}
	if !readonly || !resp[4].Result.IsError || !resp[5].Result.IsError {
		t.Fatal("invalid tool contract", resp)
	}
	for _, r := range resp[2:4] {
		if r.Result.IsError || len(r.Result.Content) != 1 || !strings.Contains(r.Result.Content[0].Text, "核对来源") {
			t.Fatal("missing handoff", r)
		}
	}
}
