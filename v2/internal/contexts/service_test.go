package contexts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func project(t *testing.T, path string) Service {
	t.Helper()
	db, err := store.OpenContextStore(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return Service{DB: db, Origin: "web"}
}

func note(name, text string, pin bool, rev int64) SaveRequest {
	return SaveRequest{Name: name, Kind: "decision", Text: text, Pinned: &pin, ExpectedRevision: &rev}
}

func TestProjectsAreIsolatedAndRejectStaleChanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "project-a")
	a, b, other := project(t, path), project(t, path), project(t, filepath.Join(root, "project-b"))
	b.Origin = "mcp"
	create := note("接口", "仅本机使用", true, 0)
	first, err := a.Save(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := b.Save(ctx, create)
	if err != nil || !reflect.DeepEqual(first, replayed) {
		t.Fatalf("replay=%#v %v", replayed, err)
	}
	if got, err := other.List(ctx, ListRequest{}); err != nil || len(got.Entries) != 0 {
		t.Fatalf("leaked into other project: %#v %v", got, err)
	}
	for _, input := range []SaveRequest{note(" ", "ok", false, 0), note("key", "\x00", false, 0), note("key", strings.Repeat("a", 4097), false, 0), {Name: "key", Kind: "note", Text: "text"}} {
		if _, err := a.Save(ctx, input); !errors.Is(err, store.ErrInvalidContext) {
			t.Fatalf("invalid input accepted: %v", err)
		}
	}
	// Two independent processes/connection pools observe the same version.
	out := make(chan error, 2)
	for i, s := range []Service{a, b} {
		go func() { _, err := s.Save(ctx, note(first.Name, fmt.Sprint(i), false, first.Revision)); out <- err }()
	}
	wins, conflicts := 0, 0
	for range 2 {
		switch err := <-out; {
		case err == nil:
			wins++
		case errors.Is(err, store.ErrRevisionConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("wins=%d conflicts=%d", wins, conflicts)
	}
	if _, err := a.Forget(ctx, DeleteRequest{first.Name, first.Revision}); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal(err)
	}
	page, err := b.List(ctx, ListRequest{})
	if err != nil || len(page.Entries) != 1 {
		t.Fatal(page, err)
	}
	if _, err := b.Forget(ctx, DeleteRequest{first.Name, page.Entries[0].Revision}); err != nil {
		t.Fatal(err)
	}
	newer, err := a.Save(ctx, create)
	if err != nil || newer.Revision <= page.Entries[0].Revision {
		t.Fatal(newer, err)
	}
	if _, err := b.Forget(ctx, DeleteRequest{first.Name, page.Entries[0].Revision}); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal(err)
	}
	_ = a.DB.Close()
	_ = b.DB.Close()
	if got, err := project(t, path).List(ctx, ListRequest{}); err != nil || len(got.Entries) != 1 || got.Entries[0] != newer {
		t.Fatal(got, err)
	}
}

func TestRecallLimitsPaginationAndSessionIsolation(t *testing.T) {
	s := project(t, t.TempDir())
	ctx := t.Context()
	for i := range 23 {
		if _, err := s.Save(ctx, note(fmt.Sprintf("杂项%d", i), "other", false, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []SaveRequest{note("固定范围", "只能访问回环地址", true, 0), note("部署方案", "SQLite", false, 0), note("tool", "MCP Server", false, 0), note("大段", "部署"+strings.Repeat("甲", 350), false, 0)} {
		if _, err := s.Save(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(ctx, ListRequest{})
	if err != nil || len(page.Entries) != 20 || page.Next < 1 {
		t.Fatal(page, err)
	}
	page, err = s.List(ctx, ListRequest{Before: page.Next})
	if err != nil || len(page.Entries) != 7 || page.Next != 0 {
		t.Fatal(page, err)
	}
	b, err := s.Recall(ctx, RecallRequest{Query: "这次如何部署 mcp 服务", MaxChars: 256})
	if err != nil || !b.Truncated || len(b.Entries) != 3 || b.Entries[0].Name != "固定范围" || b.Entries[1].Name != "部署方案" || b.Entries[2].Name != "tool" {
		t.Fatal(b, err)
	}
	latest := int64(0)
	for i := range 23 {
		turn, err := s.Append(ctx, AppendRequest{"one", &latest, fmt.Sprint(i), "answer"})
		if err != nil {
			t.Fatal(err)
		}
		latest = turn.ID
	}
	zero := int64(0)
	if _, err := s.Append(ctx, AppendRequest{"two", &zero, "secret", "other session"}); err != nil {
		t.Fatal(err)
	}
	b, err = s.Recall(ctx, RecallRequest{Session: "one"})
	if err != nil || !b.Truncated || len(b.Turns) != 6 || b.Turns[0].Question != "17" || b.Turns[5].ID != latest || b.LastTurn != latest || len(b.Entries) != 12 {
		t.Fatal(b, err)
	}
	if _, err := s.Append(ctx, AppendRequest{"one", &zero, "stale", "turn"}); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal(err)
	}
	if _, err := s.Clear(ctx, ClearRequest{"one", latest - 1}); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal(err)
	}
	page1, err := s.History(ctx, HistoryRequest{Session: "one"})
	if err != nil || page1.Turns[0].Question != "3" {
		t.Fatal(page1, err)
	}
	page2, err := s.History(ctx, HistoryRequest{Session: "one", Before: page1.Next})
	if err != nil || len(page2.Turns) != 3 || page2.Turns[2].Question != "2" {
		t.Fatal(page2, err)
	}
	if _, err := s.Clear(ctx, ClearRequest{"one", latest}); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.Sessions(ctx, PageRequest{})
	if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].Name != "two" {
		t.Fatal(sessions, err)
	}
}

func TestLocalChatRecallsBeforeGenerationAndChecksSessionAgainAtCommit(t *testing.T) {
	ctx := t.Context()
	s := project(t, t.TempDir())
	if _, err := s.Save(ctx, note("项目约束", "离线运行", true, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, note("不相关", "保密资料", false, 0)); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	turn, err := s.Append(ctx, AppendRequest{"中文", &zero, "第一问", "第一答"})
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := n.Add(1)
		var payload struct {
			Messages []ollama.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		ms := payload.Messages
		if r.URL.Path != "/api/chat" || len(ms) != 4 || ms[0].Role != "system" || !strings.Contains(ms[0].Content, "离线运行") || strings.Contains(ms[0].Content, "保密资料") || ms[1].Content != "第一问" || ms[2].Role != "assistant" || ms[2].Content != "第一答" || ms[3].Content != "再说一次" {
			t.Errorf("messages=%#v", ms)
		}
		w.Header().Set("Content-Type", "application/json")
		if count == 1 {
			fmt.Fprint(w, `{"done":true,"done_reason":"length","message":{"role":"assistant","content":"partial"}}`)
			return
		}
		if _, err := s.Append(ctx, AppendRequest{"中文", &turn.ID, "并行提交", "新答复"}); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"late reply"}}`)
	}))
	defer upstream.Close()
	s.Model = func(context.Context) (ollama.Options, error) {
		return ollama.Options{BaseURL: upstream.URL, Model: "local"}, nil
	}
	in := ChatRequest{"中文", &turn.ID, "再说一次"}
	if _, err := s.Chat(ctx, in); !errors.Is(err, ollama.ErrProtocol) {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, in); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, in); !errors.Is(err, store.ErrRevisionConflict) || n.Load() != 2 {
		t.Fatal(err, n.Load())
	}
	h, err := s.History(ctx, HistoryRequest{Session: "中文"})
	if err != nil || len(h.Turns) != 2 || h.Turns[1].Reply != "新答复" {
		t.Fatal(h, err)
	}
}
