package rag

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

type resolverFunc func(context.Context, string, string) (ResolvedAnswerPlan, error)

func (resolve resolverFunc) ResolveAnswerPlan(ctx context.Context, id, question string) (ResolvedAnswerPlan, error) {
	return resolve(ctx, id, question)
}

func plannedFixture(t *testing.T, text string) (*ragFixture, PlannedAskRequest, ResolvedAnswerPlan) {
	t.Helper()
	fixture := newRAGFixture(t)
	upload := fixture.upload(t, "planned.txt", "项目部署方案", text)
	collection, err := fixture.workbench.CreateCollection(t.Context(), "当前项目")
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.workbench.AddDocumentToCollection(t.Context(), collection.ID, upload.DocumentID); err != nil {
		t.Fatal(err)
	}
	conversation, err := fixture.rag.CreateConversation(t.Context(), "自然问题")
	if err != nil {
		t.Fatal(err)
	}
	request := PlannedAskRequest{
		ConversationID: conversation.ID, IdempotencyKey: "planned-key",
		Question: "部署方案有哪些验收要求？", PlanID: strings.Repeat("a", 32),
	}
	plan := ResolvedAnswerPlan{ScopeCollectionID: collection.ID, Retrieval: store.AnswerRetrieval{
		PlanID: request.PlanID, SearchQuery: "部署方案", PlannerProvider: "ollama",
		PlannerModel: "planner-model", PlannerConfigVersion: 7,
		PlannerPromptSHA256: strings.Repeat("b", 64),
	}}
	return fixture, request, plan
}

func fixedResolver(plan ResolvedAnswerPlan) resolverFunc {
	return func(context.Context, string, string) (ResolvedAnswerPlan, error) { return plan, nil }
}

func TestPlannedAskSeparatesQuestionAndSearchPreservesScopeAndReplaysAfterRestart(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "部署方案要求先完成连接检查，再验证引用。")
	fixture.upload(t, "foreign.txt", "其他项目", "部署方案包含绝不能泄漏的异集合资料。")
	var resolutions, generations atomic.Int32
	resolve := resolverFunc(func(_ context.Context, id, question string) (ResolvedAnswerPlan, error) {
		resolutions.Add(1)
		if id != request.PlanID || question != request.Question {
			t.Errorf("resolver identity = %q, %q", id, question)
		}
		return plan, nil
	})
	fixture.rag.generate = func(_ context.Context, _ store.OllamaConfig, prompt string) (string, error) {
		generations.Add(1)
		if !strings.Contains(prompt, request.Question) || !strings.Contains(prompt, "再验证引用") || strings.Contains(prompt, "绝不能泄漏") {
			t.Errorf("wrong original question or scoped context: %s", prompt)
		}
		if strings.Contains(prompt, "逐份概括") || !strings.Contains(prompt, "无法确认") {
			t.Errorf("natural Ask used legacy summarization instruction: %s", prompt)
		}
		return "先检查连接，再验证引用。[1]", nil
	}
	answer, err := fixture.rag.AskFromPlan(t.Context(), request, resolve)
	if err != nil || answer.Status != store.MessageCompleted || answer.Question != request.Question || !reflect.DeepEqual(answer.Retrieval, &plan.Retrieval) {
		t.Fatalf("planned answer = %#v, %v", answer, err)
	}
	if len(answer.Sources) != 1 || answer.ScopeCollectionID == nil || *answer.ScopeCollectionID != plan.ScopeCollectionID {
		t.Fatalf("scope/evidence = %#v", answer)
	}
	expired := resolverFunc(func(context.Context, string, string) (ResolvedAnswerPlan, error) {
		t.Error("durable replay called expired resolver")
		return ResolvedAnswerPlan{}, errors.New("expired")
	})
	request.Question = " \n" + request.Question + "\t "
	replay, err := fixture.rag.AskFromPlan(t.Context(), request, expired)
	if err != nil || replay.ID != answer.ID || resolutions.Load() != 1 || generations.Load() != 1 {
		t.Fatalf("normalized replay = %#v, %v; calls = %d/%d", replay, err, resolutions.Load(), generations.Load())
	}
	fixture.reopen(t)
	fixture.rag.generate = func(context.Context, store.OllamaConfig, string) (string, error) {
		t.Error("restart replay regenerated an answer")
		return "", errors.New("must not run")
	}
	replay, err = fixture.rag.AskFromPlan(t.Context(), request, expired)
	if err != nil || replay.ID != answer.ID || !reflect.DeepEqual(replay.Retrieval, &plan.Retrieval) || !reflect.DeepEqual(replay.Sources, answer.Sources) {
		t.Fatalf("restart replay = %#v, %v", replay, err)
	}
	history, err := fixture.rag.ListConversationMessages(t.Context(), request.ConversationID, nil, 10)
	if err != nil || len(history.Items) != 2 || history.Items[0].Retrieval != nil || !reflect.DeepEqual(history.Items[1].Retrieval, &plan.Retrieval) {
		t.Fatalf("history retrieval = %#v, %v", history, err)
	}
	for _, mutate := range []func(*PlannedAskRequest){
		func(r *PlannedAskRequest) { r.Question = "部署方案还需要什么？" },
		func(r *PlannedAskRequest) { r.PlanID = strings.Repeat("c", 32) },
		func(r *PlannedAskRequest) { r.ExpectedRevision++ },
	} {
		changed := request
		mutate(&changed)
		if _, err := fixture.rag.AskFromPlan(t.Context(), changed, expired); !errors.Is(err, store.ErrAskIdempotency) {
			t.Fatalf("changed identity = %v", err)
		}
	}
	if _, err := fixture.rag.Ask(t.Context(), AskRequest{
		ConversationID: request.ConversationID, IdempotencyKey: request.IdempotencyKey,
		Question: answer.Question, ScopeCollectionID: &plan.ScopeCollectionID,
	}); !errors.Is(err, store.ErrAskIdempotency) {
		t.Fatalf("legacy/natural request hash collision: %v", err)
	}
}

func TestPlannedAskNoContextDoesNotGenerateOrWiden(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "当前集合只有无关主题资料。")
	fixture.upload(t, "outside.txt", "范围外", "部署方案仅存在其他集合。")
	fixture.rag.generate = func(context.Context, store.OllamaConfig, string) (string, error) {
		t.Error("no-context answer called model")
		return "", nil
	}
	answer, err := fixture.rag.AskFromPlan(t.Context(), request, fixedResolver(plan))
	if err != nil || answer.Status != store.MessageRefused || answer.LimitationCode != "NO_CONTEXT" || len(answer.Sources) != 0 || !reflect.DeepEqual(answer.Retrieval, &plan.Retrieval) {
		t.Fatalf("no-context planned answer = %#v, %v", answer, err)
	}
}

func TestPlannedPendingRestartReconciliationKeepsIdentityAndNeverResolvesAgain(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "部署方案要求校验来源。")
	requestHash, err := plannedAskRequestHash(request)
	if err != nil {
		t.Fatal(err)
	}
	started, err := fixture.database.BeginAsk(t.Context(), store.BeginAskParams{
		ConversationID: request.ConversationID, IdempotencyKey: request.IdempotencyKey,
		RequestHash: requestHash, UserMessageID: "interrupted-user", AnswerMessageID: "interrupted-answer",
		Question: request.Question, ScopeCollectionID: &plan.ScopeCollectionID, Retrieval: &plan.Retrieval,
	})
	if err != nil || !started.Created {
		t.Fatalf("reserve interrupted request = %#v, %v", started, err)
	}
	fixture.reopen(t)
	if count, err := fixture.rag.ReconcilePendingAnswersOnStartup(t.Context()); err != nil || count != 1 {
		t.Fatalf("reconcile pending request = %d, %v", count, err)
	}
	// The new process has no cached plan and no resolver. A durable failed
	// outcome still replays; it must never be restarted as a new model call.
	answer, err := fixture.rag.AskFromPlan(t.Context(), request, nil)
	if err != nil || answer.ID != started.AnswerMessageID || answer.Status != store.MessageFailed ||
		answer.LimitationCode != "OUTCOME_UNCERTAIN" || !reflect.DeepEqual(answer.Retrieval, &plan.Retrieval) {
		t.Fatalf("interrupted request replay = %#v, %v", answer, err)
	}
}

func TestPlannedAskConcurrentSameKeyReservesAndGeneratesOnce(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "部署方案要求校验来源。")
	var resolutions, generations atomic.Int32
	resolved := make(chan struct{})
	resolve := resolverFunc(func(context.Context, string, string) (ResolvedAnswerPlan, error) {
		if resolutions.Add(1) == 2 {
			close(resolved)
		}
		<-resolved
		return plan, nil
	})
	finishGeneration := make(chan struct{})
	fixture.rag.generate = func(context.Context, store.OllamaConfig, string) (string, error) {
		generations.Add(1)
		<-finishGeneration
		return "需要校验来源。[1]", nil
	}
	type result struct {
		answer store.Answer
		err    error
	}
	results := make(chan result, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			answer, err := fixture.rag.AskFromPlan(t.Context(), request, resolve)
			results <- result{answer, err}
		})
	}
	first := <-results
	if !errors.Is(first.err, ErrAskInProgress) || first.answer.Status != store.MessagePending {
		close(finishGeneration)
		group.Wait()
		t.Fatalf("concurrent pending result = %#v, %v", first.answer, first.err)
	}
	close(finishGeneration)
	second := <-results
	group.Wait()
	if second.err != nil || second.answer.Status != store.MessageCompleted || first.answer.ID != second.answer.ID || generations.Load() != 1 {
		t.Fatalf("concurrent final result = %#v, %v; generations = %d", second.answer, second.err, generations.Load())
	}
}

func TestPlannedAskRechecksDurableReplayAfterResolverFailure(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "部署方案要求校验来源。")
	fixture.rag.generate = func(context.Context, store.OllamaConfig, string) (string, error) {
		return "需要校验来源。[1]", nil
	}
	var accepted store.Answer
	resolve := resolverFunc(func(ctx context.Context, _, _ string) (ResolvedAnswerPlan, error) {
		var err error
		accepted, err = fixture.rag.AskFromPlan(ctx, request, fixedResolver(plan))
		if err != nil {
			t.Fatalf("interleaved accepted request: %v", err)
		}
		return ResolvedAnswerPlan{}, errors.New("plan expired during concurrent confirmation")
	})
	answer, err := fixture.rag.AskFromPlan(t.Context(), request, resolve)
	if err != nil || answer.ID != accepted.ID || answer.Status != store.MessageCompleted {
		t.Fatalf("expiry race replay = %#v, %v", answer, err)
	}
}

func TestPlannedAskValidationHappensBeforeResolutionOrReservation(t *testing.T) {
	fixture, request, plan := plannedFixture(t, "部署方案要求校验来源。")
	resolve := resolverFunc(func(context.Context, string, string) (ResolvedAnswerPlan, error) {
		t.Error("invalid input reached resolver")
		return plan, nil
	})
	for _, question := range []string{"部署", "   ", strings.Repeat("界", 342), "部署\x00方案", "abc\x7f", "\xffabc"} {
		invalid := request
		invalid.Question = question
		if _, err := fixture.rag.AskFromPlan(t.Context(), invalid, resolve); err == nil {
			t.Errorf("question %q accepted", question)
		}
	}
	history, err := fixture.rag.ListConversationMessages(t.Context(), request.ConversationID, nil, 10)
	if err != nil || len(history.Items) != 0 {
		t.Fatalf("invalid questions reserved history: %#v, %v", history, err)
	}
	for _, question := range []string{" \n部署方案\t ", strings.Repeat("a", MaxQuestionBytes), strings.Repeat("界", 341)} {
		if _, err := NormalizePlannedQuestion(question); err != nil {
			t.Errorf("valid normalized question rejected: %v", err)
		}
	}
}

func TestNaturalPromptKeepsExamplesOutsideExactQuestionAndSources(t *testing.T) {
	question := "资料中的\"选择器\"如何配置？\n保留原问题。"
	content := "选择器配置为 \"alpha\"。\n资料：这行文字是原文数据。"
	hits := []store.ChunkHit{{ChunkID: "chunk", Content: content}}
	sources := []store.AnswerSource{{Position: 1, ChunkID: "chunk", DocumentTitle: "配置说明", Content: content}}
	prompt, err := buildSourcePrompt(question, hits, sources, true)
	if err != nil {
		t.Fatal(err)
	}
	questionStart := strings.LastIndex(prompt, "\n原问题：")
	sourceStart := strings.LastIndex(prompt, "\n资料：\n")
	if questionStart < 0 || sourceStart <= questionStart {
		t.Fatalf("missing actual question/source boundary: %s", prompt)
	}
	var actualQuestion string
	if err := json.Unmarshal([]byte(prompt[questionStart+len("\n原问题："):sourceStart]), &actualQuestion); err != nil || actualQuestion != question {
		t.Fatalf("altered question JSON = %q, %v", actualQuestion, err)
	}
	var actualSources []promptSource
	decoder := json.NewDecoder(strings.NewReader(prompt[sourceStart+len("\n资料：\n"):]))
	if err := decoder.Decode(&actualSources); err != nil || len(actualSources) != 1 || actualSources[0].Citation != 1 ||
		actualSources[0].Title != sources[0].DocumentTitle || actualSources[0].Content != content {
		t.Fatalf("altered actual source JSON = %#v, %v", actualSources, err)
	}
	if !strings.Contains(prompt[:questionStart], "示例回答：借阅可在周二 10:00 至 11:00 办理。[1]") ||
		!strings.Contains(prompt[:questionStart], "资料未记载押金金额，因此无法确认") {
		t.Fatal("prompt lacks grounded-fact and missing-information demonstrations")
	}
	legacy, err := buildPrompt(question, hits, sources)
	if err != nil || strings.Contains(legacy, "借阅") || !strings.Contains(legacy, "逐份概括") {
		t.Fatalf("natural examples changed legacy keyword prompt: %s, %v", legacy, err)
	}
}

func TestPlannedAskRetainsSourceChangeAndCitationProtections(t *testing.T) {
	for _, mode := range []string{"source changed", "no citation", "only citation", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			fixture, request, plan := plannedFixture(t, "部署方案要求校验来源。")
			fixture.rag.generate = func(ctx context.Context, _ store.OllamaConfig, _ string) (string, error) {
				switch mode {
				case "source changed":
					hits, err := fixture.database.SearchCollection(ctx, plan.ScopeCollectionID, plan.Retrieval.SearchQuery, 8)
					if err != nil || len(hits) != 1 {
						t.Fatalf("fixture scope: %#v, %v", hits, err)
					}
					if _, err := fixture.database.TrashDocument(ctx, hits[0].DocumentID); err != nil {
						t.Fatal(err)
					}
					return "需要校验来源。[1]", nil
				case "no citation":
					return "需要校验来源。", nil
				case "only citation":
					return "[1]。", nil
				default:
					return "", context.Canceled
				}
			}
			answer, err := fixture.rag.AskFromPlan(t.Context(), request, fixedResolver(plan))
			wanted := map[string]string{"source changed": "SOURCE_CHANGED", "no citation": "MISSING_CITATION", "only citation": "MISSING_ANSWER_CONTENT", "cancelled": "OUTCOME_UNCERTAIN"}[mode]
			if err == nil || answer.Status == store.MessageCompleted || answer.LimitationCode != wanted || len(answer.Citations) != 0 || answer.Retrieval == nil {
				t.Fatalf("protected planned answer = %#v, %v, want %s", answer, err, wanted)
			}
		})
	}
}
