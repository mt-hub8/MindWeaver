package sqlite

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testRetrieval() *AnswerRetrieval {
	return &AnswerRetrieval{
		PlanID: strings.Repeat("a", 32), SearchQuery: "知识库", PlannerProvider: "ollama",
		PlannerModel: "qwen2.5:1.5b", PlannerConfigVersion: 3, PlannerPromptSHA256: strings.Repeat("c", 64),
	}
}

func TestAcceptedRetrievalIsAtomicDurableAndCascadesWithConversation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retrieval.db")
	database := openTestStore(t, path, newFakeClock(testTime))
	if _, err := database.SaveOllamaConfig(t.Context(), SaveOllamaConfigParams{
		Endpoint: "http://127.0.0.1:11434", Model: "answer-model", Timeout: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateConversation(t.Context(), "conversation", "Planned"); err != nil {
		t.Fatal(err)
	}
	scope := "selected-collection"
	params := testBeginAsk("conversation", "key", "user", "answer", &scope)
	params.Retrieval = testRetrieval()
	started, err := database.BeginAsk(t.Context(), params)
	if err != nil || !started.Created {
		t.Fatalf("begin = %#v, %v", started, err)
	}
	pending, found, err := database.LookupAskReplay(t.Context(), params.ConversationID, params.IdempotencyKey, params.RequestHash)
	if err != nil || !found || pending.Status != MessagePending || !reflect.DeepEqual(pending.Retrieval, params.Retrieval) {
		t.Fatalf("atomic pending provenance = %#v, %v, %v", pending, found, err)
	}
	if _, found, err := database.LookupAskReplay(t.Context(), "conversation", "missing", params.RequestHash); err != nil || found {
		t.Fatalf("missing replay = %v, %v", found, err)
	}
	if _, _, err := database.LookupAskReplay(t.Context(), "conversation", "key", strings.Repeat("d", 64)); !errors.Is(err, ErrAskIdempotency) {
		t.Fatalf("changed hash = %v", err)
	}
	if err := database.RefuseAnswer(t.Context(), pending.ID, "没有相关资料。", "NO_CONTEXT"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	answer, found, err := reopened.LookupAskReplay(t.Context(), "conversation", "key", params.RequestHash)
	if err != nil || !found || answer.Status != MessageRefused || !reflect.DeepEqual(answer.Retrieval, params.Retrieval) {
		t.Fatalf("reopened provenance = %#v, %v, %v", answer, found, err)
	}
	if deleted, err := reopened.DeleteConversation(t.Context(), "conversation", 1); err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	assertRowCount(t, reopened, "answer_retrievals", 0)
	if err := reopened.IntegrityCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidRetrievalNeverPartiallyReservesAnAnswer(t *testing.T) {
	database := newRAGStore(t)
	if _, err := database.CreateConversation(t.Context(), "conversation", "Planned"); err != nil {
		t.Fatal(err)
	}
	scope := "collection-a"
	base := testBeginAsk("conversation", "key", "user", "answer", &scope)
	for _, mutate := range []func(*BeginAskParams){
		func(p *BeginAskParams) { p.ScopeCollectionID = nil },
		func(p *BeginAskParams) { p.Retrieval.PlanID = "invalid" },
		func(p *BeginAskParams) { p.Retrieval.SearchQuery = "知识" },
		func(p *BeginAskParams) { p.Retrieval.SearchQuery = strings.Repeat("界", 342) },
		func(p *BeginAskParams) { p.Retrieval.PlannerConfigVersion = 0 },
		func(p *BeginAskParams) { p.Retrieval.PlannerProvider = "unknown" },
		func(p *BeginAskParams) { p.Retrieval.PlannerPromptSHA256 = strings.Repeat("Z", 64) },
	} {
		params := base
		params.Retrieval = testRetrieval()
		mutate(&params)
		if _, err := database.BeginAsk(t.Context(), params); err == nil {
			t.Fatalf("accepted invalid %#v", params)
		}
	}
	assertRowCount(t, database, "conversation_messages", 0)
	assertRowCount(t, database, "ask_requests", 0)
	assertRowCount(t, database, "answer_retrievals", 0)
	conversation, err := database.GetConversation(t.Context(), "conversation")
	if err != nil || conversation.Revision != 0 {
		t.Fatalf("invalid metadata advanced revision: %#v, %v", conversation, err)
	}
	// Force an insertion failure after messages and ask_requests have been
	// inserted. The transaction must roll every one of those writes back.
	if _, err := database.db.ExecContext(t.Context(), `CREATE TRIGGER reject_retrieval BEFORE INSERT ON answer_retrievals BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	base.Retrieval = testRetrieval()
	if _, err := database.BeginAsk(t.Context(), base); err == nil {
		t.Fatal("injected metadata write failure succeeded")
	}
	assertRowCount(t, database, "conversation_messages", 0)
	assertRowCount(t, database, "ask_requests", 0)
	assertRowCount(t, database, "answer_retrievals", 0)
}

func TestRetrievalMigrationPreservesLegacyAcceptedAnswers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-v7.db")
	createSchemaFixture(t, path, 7)
	fixture, err := openConfiguredFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := &Store{db: fixture, now: func() time.Time { return testTime }}
	if _, err := legacy.SaveOllamaConfig(t.Context(), SaveOllamaConfigParams{
		Endpoint: "http://127.0.0.1:11434", Model: "legacy-model", Timeout: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.CreateConversation(t.Context(), "legacy-conversation", "Legacy"); err != nil {
		t.Fatal(err)
	}
	params := testBeginAsk("legacy-conversation", "legacy-key", "legacy-user", "legacy-answer", nil)
	if _, err := legacy.BeginAsk(t.Context(), params); err != nil {
		t.Fatal(err)
	}
	if err := legacy.RefuseAnswer(t.Context(), "legacy-answer", "没有资料。", "NO_CONTEXT"); err != nil {
		t.Fatal(err)
	}
	// Verify historical backups without applying migrations or requiring a
	// table which the exact stored schema version never contained.
	if err := CheckCanonicalConsistency(t.Context(), fixture); err != nil {
		t.Fatalf("read-only v7 canonical verification: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	answer, found, err := upgraded.LookupAskReplay(t.Context(), params.ConversationID, params.IdempotencyKey, params.RequestHash)
	if err != nil || !found || answer.ID != "legacy-answer" || answer.Status != MessageRefused || answer.Retrieval != nil || answer.Question != params.Question {
		t.Fatalf("upgraded legacy answer = %#v, %v, %v", answer, found, err)
	}
	assertRowCount(t, upgraded, "answer_retrievals", 0)
	if err := upgraded.IntegrityCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCanonicalRetrievalGraphAcceptsLegacyAndHistoricalScopedAnswers(t *testing.T) {
	database := newRAGStore(t)
	for _, id := range []string{"legacy", "planned"} {
		if _, err := database.CreateConversation(t.Context(), id, "History"); err != nil {
			t.Fatal(err)
		}
		params := testBeginAsk(id, "key", "user-"+id, "answer-"+id, nil)
		if id == "planned" {
			// Historical scope need not resolve to a current collection.
			scope := "previously-selected-collection"
			params.ScopeCollectionID = &scope
			params.Retrieval = testRetrieval()
		}
		if _, err := database.BeginAsk(t.Context(), params); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CanonicalConsistencyCheck(t.Context()); err != nil {
		t.Fatalf("valid legacy and scoped retrieval graph: %v", err)
	}
}

func TestCanonicalRetrievalGraphRejectsGlobalScopeThatSQLiteAccepts(t *testing.T) {
	database := newRAGStore(t)
	if _, err := database.CreateConversation(t.Context(), "planned", "History"); err != nil {
		t.Fatal(err)
	}
	scope := "collection-a"
	params := testBeginAsk("planned", "key", "user", "answer", &scope)
	params.Retrieval = testRetrieval()
	if _, err := database.BeginAsk(t.Context(), params); err != nil {
		t.Fatal(err)
	}
	// NULL scope is valid for legacy keyword Ask and cannot be rejected by
	// that table's existing CHECK. It is invalid once retrieval provenance
	// marks the same request as a planned, scoped answer.
	if _, err := database.db.ExecContext(t.Context(), `
		UPDATE ask_requests SET scope_collection_id = NULL WHERE answer_message_id = 'answer'
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.IntegrityCheck(t.Context()); err != nil {
		t.Fatalf("SQLite structural check should accept the fixture: %v", err)
	}
	if err := database.CanonicalConsistencyCheck(t.Context()); !errors.Is(err, ErrCanonicalConsistency) || !strings.Contains(err.Error(), "answer retrieval graph") {
		t.Fatalf("unscoped planned answer corruption was not rejected: %v", err)
	}
}

func TestCanonicalRetrievalGraphDoesNotIgnoreMissingMigratedTable(t *testing.T) {
	database := newRAGStore(t)
	if _, err := database.db.ExecContext(t.Context(), `DROP TABLE answer_retrievals`); err != nil {
		t.Fatal(err)
	}
	if err := database.CanonicalConsistencyCheck(t.Context()); err == nil || !strings.Contains(err.Error(), "answer retrieval graph") {
		t.Fatalf("missing migrated retrieval table was silently ignored: %v", err)
	}
}
