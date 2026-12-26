package contexts

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func TestRecallCountsRunesAndKeepsWholeEntries(t *testing.T) {
	s := project(t, t.TempDir())
	ctx := t.Context()
	if _, err := s.Save(ctx, note("界", strings.Repeat("🌏", 256), true, 0)); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{-1, 255, 12001} {
		if _, err := s.Recall(ctx, RecallRequest{MaxChars: limit}); !errors.Is(err, store.ErrInvalidContext) {
			t.Fatalf("limit %d returned %v", limit, err)
		}
	}
	for _, limit := range []int{0, 256, 257, 12000} {
		bundle, err := s.Recall(ctx, RecallRequest{MaxChars: limit})
		wantOmitted := limit == 256
		if err != nil || bundle.Truncated != wantOmitted || (len(bundle.Entries) == 0) != wantOmitted {
			t.Fatalf("limit %d returned %d entries, truncated=%v, err=%v", limit, len(bundle.Entries), bundle.Truncated, err)
		}
	}
}

func TestRecallPinsThenNewestTiesAtCutoff(t *testing.T) {
	s := project(t, t.TempDir())
	ctx := t.Context()
	if _, err := s.Save(ctx, note("约束", "始终保留", true, 0)); err != nil {
		t.Fatal(err)
	}
	for i := range 13 {
		if _, err := s.Save(ctx, note(fmt.Sprint(i), "same", false, 0)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.Recall(ctx, RecallRequest{Query: "SAME"})
	if err != nil || !b.Truncated || len(b.Entries) != 12 || b.Entries[0].Name != "约束" {
		t.Fatalf("unexpected recall result: %+v, err=%v", b, err)
	}
	for i, entry := range b.Entries[1:] {
		if entry.Name != fmt.Sprint(12-i) {
			t.Fatalf("tie %d returned %q", i, entry.Name)
		}
	}
}

func TestRecallReservesRecentDialogueBeforeNotes(t *testing.T) {
	s := project(t, t.TempDir())
	ctx := t.Context()
	last := int64(0)
	for i := range 2 {
		turn, err := s.Append(ctx, AppendRequest{"session", &last, fmt.Sprint(i), strings.Repeat("好", 127)})
		if err != nil {
			t.Fatal(err)
		}
		last = turn.ID
	}
	if _, err := s.Save(ctx, note("注", strings.Repeat("字", 127), false, 0)); err != nil {
		t.Fatal(err)
	}
	b, err := s.Recall(ctx, RecallRequest{Session: "session", MaxChars: 256})
	if err != nil || !b.Truncated || len(b.Entries) != 1 || len(b.Turns) != 1 || b.Turns[0].ID != last || b.LastTurn != last {
		t.Fatalf("unexpected recall result: %+v, err=%v", b, err)
	}
	b, err = s.Recall(ctx, RecallRequest{Session: "session", MaxChars: 256, Query: "no match"})
	if err != nil || b.Truncated || len(b.Entries) != 0 || len(b.Turns) != 2 || b.Turns[0].ID >= b.Turns[1].ID {
		t.Fatalf("unused note budget did not return to history: %+v, err=%v", b, err)
	}
}
