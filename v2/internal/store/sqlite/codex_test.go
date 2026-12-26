package sqlite

import (
	"errors"
	"testing"
)

func TestCodexAtomicCursorAcrossProcesses(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *ContextStore {
		t.Helper()
		db, err := OpenContextStore(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	a, b := open(), open()
	initial, err := a.OpenCodexSession(ctx, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	pending := CodexTurn{Session: "one", Turn: "first", Mode: "new", Goal: "temporary"}
	if err := a.BeginCodexTurn(ctx, initial, pending); err != nil {
		t.Fatal(err)
	}
	if err := b.BeginCodexTurn(ctx, initial, pending); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("stale cursor accepted", err)
	}
	bad := Entry{Name: "交接/测试", Kind: "handoff", Origin: "codex"}
	if err := a.FinishCodexTurn(ctx, pending, &bad, false); !errors.Is(err, ErrInvalidContext) {
		t.Fatal("accepted empty record", err)
	}
	got, err := b.OpenCodexSession(ctx, "one", false)
	if err != nil || got != pending {
		t.Fatal("failed write did not roll back", got, err)
	}
	done := make(chan error, 2)
	for i, db := range []*ContextStore{a, b} {
		go func() {
			entry := Entry{Name: "交接/测试", Kind: "handoff", Text: []string{"first", "second"}[i], Origin: "codex"}
			done <- db.FinishCodexTurn(ctx, pending, &entry, false)
		}()
	}
	x, y := <-done, <-done
	if (x == nil) == (y == nil) || !errors.Is(errors.Join(x, y), ErrRevisionConflict) {
		t.Fatal("expected one writer", x, y)
	}
	cur, err := a.OpenCodexSession(ctx, "one", false)
	if err != nil || cur.Goal != "" || cur.Mode != "" || cur.Revision < 1 {
		t.Fatal("cursor did not advance", cur, err)
	}
	var rev int64
	if err := b.store.db.QueryRowContext(ctx, "SELECT revision FROM context_entries").Scan(&rev); err != nil || rev != cur.Revision {
		t.Fatal(rev, cur, err)
	}
	other := CodexTurn{Session: "two", Mode: "update", Revision: rev, Turn: "second"}
	if err := b.BeginCodexTurn(ctx, CodexTurn{Session: "two"}, other); err != nil {
		t.Fatal(err)
	}
	manual := Entry{Name: "交接/测试", Kind: "handoff", Text: "updated", Origin: "web"}
	if _, err := a.Save(ctx, manual, rev); err != nil {
		t.Fatal(err)
	}
	bad.Text = "late edit"
	if err := b.FinishCodexTurn(ctx, other, &bad, false); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("late edit", err)
	}
	got, err = b.OpenCodexSession(ctx, "two", false)
	if err != nil || got.Mode != "" || got.Revision != 0 {
		t.Fatal("conflict left a pending turn", got, err)
	}
	if _, err := a.store.db.ExecContext(ctx, "UPDATE codex_sessions SET updated_at=0"); err != nil {
		t.Fatal(err)
	}
	cur, err = b.OpenCodexSession(ctx, "one", false)
	if err != nil || cur != initial {
		t.Fatal("expired binding retained", cur, err)
	}
}
