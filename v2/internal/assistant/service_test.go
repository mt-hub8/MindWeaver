package assistant

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

type testPlanner struct {
	version atomic.Int64
	calls   atomic.Int64
	plan    func(context.Context, string) (GeneratedPlan, error)
}

func (p *testPlanner) Plan(ctx context.Context, text string) (GeneratedPlan, error) {
	p.calls.Add(1)
	if p.plan != nil {
		return p.plan(ctx, text)
	}
	return GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: p.version.Load(), Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()}, nil
}

func (p *testPlanner) CurrentVersion(context.Context) (int64, error) {
	return p.version.Load(), nil
}

type testSearch struct {
	search func(context.Context, string, string, int) ([]store.ChunkHit, error)
	calls  atomic.Int64
}

func (s *testSearch) SearchCollection(ctx context.Context, id, query string, limit int) ([]store.ChunkHit, error) {
	s.calls.Add(1)
	if s.search != nil {
		return s.search(ctx, id, query, limit)
	}
	return []store.ChunkHit{}, nil
}

type testCollections struct {
	get func(context.Context, string) (store.Collection, error)
}

func (c *testCollections) GetCollection(ctx context.Context, id string) (store.Collection, error) {
	if c.get != nil {
		return c.get(ctx, id)
	}
	return store.Collection{ID: id, Revision: 1}, nil
}

func newTestService(t *testing.T) (*Service, *testPlanner, *testSearch, *testCollections) {
	t.Helper()
	planner := &testPlanner{}
	planner.version.Store(1)
	search := &testSearch{}
	collections := &testCollections{}
	service, err := New(planner, search, collections)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		service.Quiesce()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := service.Wait(ctx); err != nil {
			t.Errorf("service did not drain: %v", err)
		}
	})
	return service, planner, search, collections
}

func TestPreviewBindsServerOwnedScopeAndExecuteReadsCurrentData(t *testing.T) {
	service, planner, search, _ := newTestService(t)
	planner.plan = func(ctx context.Context, request string) (GeneratedPlan, error) {
		if request != "请找年度预算资料" {
			t.Fatalf("request was not trimmed: %q", request)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > maxGenerationTime {
			t.Fatal("generation missing bounded deadline")
		}
		return GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()}, nil
	}
	preview, err := service.Preview(context.Background(), "collection-a", " 请找年度预算资料 ")
	if err != nil {
		t.Fatal(err)
	}
	if preview.CollectionID != "collection-a" || preview.ResultLimit != 8 || preview.PromptVersion != PromptVersion || len(preview.PlanID) != 32 {
		t.Fatalf("incorrect preview: %#v", preview)
	}
	if search.calls.Load() != 0 {
		t.Fatal("preview executed a search")
	}
	search.search = func(_ context.Context, collection, query string, limit int) ([]store.ChunkHit, error) {
		if collection != "collection-a" || query != "年度预算" || limit != 8 {
			t.Fatalf("incorrect scoped search: %q %q %d", collection, query, limit)
		}
		return []store.ChunkHit{{ChunkID: "new-current-chunk", Content: "刚刚更新的年度预算"}}, nil
	}
	// Mutating the client projection cannot modify the cached plan.
	preview.CollectionID = "collection-b"
	preview.SearchQuery = "other phrase"
	preview.ResultLimit = 100
	result, err := service.Execute(context.Background(), preview.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 1 || result.Hits[0].ChunkID != "new-current-chunk" || result.Preview.CollectionID != "collection-a" {
		t.Fatalf("incorrect execution result: %#v", result)
	}
	if planner.calls.Load() != 1 {
		t.Fatal("execute generated another model plan")
	}
}

func TestPreviewRejectsInvalidRequestsBeforeCallingDependencies(t *testing.T) {
	service, planner, _, collections := newTestService(t)
	collections.get = func(context.Context, string) (store.Collection, error) {
		t.Fatal("invalid request reached collection reader")
		return store.Collection{}, nil
	}
	for _, tc := range []struct{ collection, request string }{
		{"", "年度预算"}, {" padded ", "年度预算"}, {"line\nbreak", "年度预算"},
		{strings.Repeat("a", 256), "年度预算"}, {"ok", " "},
		{"ok", strings.Repeat("a", MaxRequestBytes+1)}, {"ok", string([]byte{0xff})},
		{"ok", strings.Repeat(" ", MaxRequestBytes) + "预算资料"},
	} {
		if _, err := service.Preview(context.Background(), tc.collection, tc.request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("Preview(%q, %q): %v", tc.collection, tc.request, err)
		}
	}
	if planner.calls.Load() != 0 {
		t.Fatal("invalid request reached model")
	}
}

func TestRequestLimitCountsRawUTF8Bytes(t *testing.T) {
	service, _, _, _ := newTestService(t)
	request := strings.Repeat("预", MaxRequestBytes/3) + "a"
	if len(request) != MaxRequestBytes {
		t.Fatal("incorrect boundary fixture")
	}
	if _, err := service.Preview(context.Background(), "collection", request); err != nil {
		t.Fatalf("request at byte limit: %v", err)
	}
	if _, err := service.Preview(context.Background(), "collection", request+" "); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("raw request over byte limit was accepted after trimming: %v", err)
	}
}

func TestExecuteEnforcesResultLimitOnSearchOutput(t *testing.T) {
	service, _, search, _ := newTestService(t)
	preview, err := service.Preview(context.Background(), "collection", "年度预算")
	if err != nil {
		t.Fatal(err)
	}
	search.search = func(context.Context, string, string, int) ([]store.ChunkHit, error) {
		return make([]store.ChunkHit, ResultLimit+3), nil
	}
	result, err := service.Execute(context.Background(), preview.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != ResultLimit {
		t.Fatalf("returned %d hits; maximum is %d", len(result.Hits), ResultLimit)
	}
}

func TestNilContextsReturnErrorsWithoutAdmittingWork(t *testing.T) {
	service, planner, search, _ := newTestService(t)
	if _, err := service.Preview(nil, "collection", "年度预算"); err == nil {
		t.Fatal("Preview accepted nil context")
	}
	if _, err := service.Execute(nil, strings.Repeat("a", 32)); err == nil {
		t.Fatal("Execute accepted nil context")
	}
	if err := service.Wait(nil); err == nil {
		t.Fatal("Wait accepted nil context")
	}
	if planner.calls.Load() != 0 || search.calls.Load() != 0 || service.active != 0 {
		t.Fatal("nil context admitted work")
	}
}

func TestPreviewRequiresExistingCollectionAndExecuteRechecksIt(t *testing.T) {
	service, planner, search, collections := newTestService(t)
	missing := errors.New("test: collection missing")
	collections.get = func(context.Context, string) (store.Collection, error) { return store.Collection{}, missing }
	if _, err := service.Preview(context.Background(), "gone", "年度预算"); !errors.Is(err, missing) {
		t.Fatalf("preview: %v", err)
	}
	if planner.calls.Load() != 0 {
		t.Fatal("missing collection reached model")
	}
	collections.get = nil
	preview, err := service.Preview(context.Background(), "present", "年度预算")
	if err != nil {
		t.Fatal(err)
	}
	collections.get = func(context.Context, string) (store.Collection, error) { return store.Collection{}, missing }
	if _, err := service.Execute(context.Background(), preview.PlanID); !errors.Is(err, missing) {
		t.Fatalf("execute: %v", err)
	}
	if search.calls.Load() != 0 {
		t.Fatal("deleted collection reached search")
	}
}

func TestConfigChangesRejectGenerationAndCachedPlan(t *testing.T) {
	service, planner, search, _ := newTestService(t)
	preview, err := service.Preview(context.Background(), "collection", "年度预算")
	if err != nil {
		t.Fatal(err)
	}
	planner.version.Store(2)
	if _, err := service.Execute(context.Background(), preview.PlanID); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("stale cached plan: %v", err)
	}
	planner.plan = func(context.Context, string) (GeneratedPlan, error) {
		return GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()}, nil
	}
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("configuration changed during generation: %v", err)
	}
	if search.calls.Load() != 0 || len(service.plans) != 1 {
		t.Fatal("stale generation was published or executed")
	}
}

func TestNonSearchPlanCannotExecute(t *testing.T) {
	for _, action := range []string{ActionClarify, ActionUnsupported} {
		t.Run(action, func(t *testing.T) {
			service, planner, search, _ := newTestService(t)
			planner.plan = func(context.Context, string) (GeneratedPlan, error) {
				return GeneratedPlan{Plan: Plan{Action: action, Message: "请说明要查找的资料。"}, ProviderConfigVersion: 1, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()}, nil
			}
			preview, err := service.Preview(context.Background(), "collection", "年度预算")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Execute(context.Background(), preview.PlanID); !errors.Is(err, ErrPlanNotExecutable) {
				t.Fatalf("Execute: %v", err)
			}
			if search.calls.Load() != 0 {
				t.Fatal("nonsearch plan reached search")
			}
		})
	}
}

func TestInvalidGeneratedPlanIsNeverPublished(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	for _, generated := range []GeneratedPlan{
		{Plan: Plan{Action: "delete"}, ProviderConfigVersion: 1, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()},
		{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 0, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()},
		{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: ""},
		{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: strings.Repeat("m", 256)},
	} {
		planner.plan = func(context.Context, string) (GeneratedPlan, error) { return generated, nil }
		if _, err := service.Preview(context.Background(), "collection", "年度预算"); !errors.Is(err, ErrInvalidPlan) {
			t.Fatalf("invalid generated plan: %v", err)
		}
	}
	if len(service.plans) != 0 {
		t.Fatal("invalid plan cached")
	}
}

func TestPreviewPublishesActualPromptIdentityAndRejectsMismatch(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	digest := strings.Repeat("a", 64)
	generated := GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"},
		ProviderConfigVersion: 1, Model: "served-model", Provider: "openai-compatible",
		PromptVersion: "collection-search-sha256-" + digest, PromptSHA256: digest}
	planner.plan = func(context.Context, string) (GeneratedPlan, error) { return generated, nil }
	preview, err := service.Preview(t.Context(), "selected", "年度预算")
	if err != nil || preview.PromptVersion != generated.PromptVersion || preview.PromptSHA256 != digest || preview.Provider != generated.Provider {
		t.Fatalf("actual identity lost: %#v %v", preview, err)
	}
	for _, mutate := range []func(*GeneratedPlan){
		func(p *GeneratedPlan) { p.Provider = "unknown" },
		func(p *GeneratedPlan) { p.PromptVersion = PromptVersion },
		func(p *GeneratedPlan) { p.PromptSHA256 = "" },
		func(p *GeneratedPlan) { p.PromptSHA256 = strings.Repeat("A", 64) },
		func(p *GeneratedPlan) { p.PromptSHA256 = strings.Repeat("g", 64) },
	} {
		bad := generated
		mutate(&bad)
		planner.plan = func(context.Context, string) (GeneratedPlan, error) { return bad, nil }
		if _, err := service.Preview(t.Context(), "selected", "年度预算"); !errors.Is(err, ErrInvalidPlan) {
			t.Fatalf("invalid identity accepted: %v", err)
		}
	}
}

func TestPlanCapacityAndExactExpiry(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	now := time.Date(2026, 9, 11, 0, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }
	var first Preview
	for range maxCachedPlans {
		preview, err := service.Preview(context.Background(), "collection", "年度预算")
		if err != nil {
			t.Fatal(err)
		}
		if first.PlanID == "" {
			first = preview
		}
	}
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); !errors.Is(err, ErrBusy) {
		t.Fatalf("full cache: %v", err)
	}
	if planner.calls.Load() != maxCachedPlans {
		t.Fatal("full cache invoked model")
	}
	now = now.Add(planTTL)
	if _, err := service.Execute(context.Background(), first.PlanID); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("expiry boundary: %v", err)
	}
	if len(service.plans) != 0 {
		t.Fatal("expired plans were not pruned")
	}
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); err != nil {
		t.Fatalf("expired capacity not reclaimed: %v", err)
	}
	for _, id := range []string{"", strings.Repeat("z", 32), strings.ToUpper(first.PlanID), strings.Repeat("0", 32)} {
		if _, err := service.Execute(context.Background(), id); !errors.Is(err, ErrPlanExpired) {
			t.Fatalf("unknown ID %q: %v", id, err)
		}
	}
}

func TestAdmissionLimitCancellationAndQuiesce(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	started := make(chan struct{}, maxOperations)
	planner.plan = func(ctx context.Context, _ string) (GeneratedPlan, error) {
		started <- struct{}{}
		<-ctx.Done()
		return GeneratedPlan{}, ctx.Err()
	}
	results := make(chan error, maxOperations)
	for range maxOperations {
		go func() {
			_, err := service.Preview(context.Background(), "collection", "年度预算")
			results <- err
		}()
	}
	for range maxOperations {
		<-started
	}
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); !errors.Is(err, ErrBusy) {
		t.Fatalf("third operation: %v", err)
	}
	service.Quiesce()
	for range maxOperations {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatalf("active operation was not canceled: %v", err)
		}
	}
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); !errors.Is(err, ErrClosed) {
		t.Fatalf("admission after quiesce: %v", err)
	}
	if len(service.plans) != 0 {
		t.Fatal("quiesced service retained plans")
	}
}

func TestCallerCancellationReleasesCapacity(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	started := make(chan struct{})
	planner.plan = func(ctx context.Context, _ string) (GeneratedPlan, error) {
		close(started)
		<-ctx.Done()
		return GeneratedPlan{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := service.Preview(ctx, "collection", "年度预算"); result <- err }()
	<-started
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preview: %v", err)
	}
	planner.plan = nil
	if _, err := service.Preview(context.Background(), "collection", "年度预算"); err != nil {
		t.Fatalf("capacity not released: %v", err)
	}
}

func TestQuiesceDoesNotPublishLateModelResult(t *testing.T) {
	service, planner, _, _ := newTestService(t)
	started := make(chan struct{})
	release := make(chan struct{})
	planner.plan = func(context.Context, string) (GeneratedPlan, error) {
		close(started)
		<-release // Deliberately simulates a provider that ignores cancellation.
		return GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: "test-model", Provider: "ollama", PromptVersion: PromptVersion, PromptSHA256: PromptSHA256()}, nil
	}
	result := make(chan error, 1)
	go func() { _, err := service.Preview(context.Background(), "collection", "年度预算"); result <- err }()
	<-started
	service.Quiesce()
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) && !errors.Is(err, ErrClosed) {
		t.Fatalf("late model result: %v", err)
	}
	if len(service.plans) != 0 {
		t.Fatal("late result published after quiesce")
	}
}

func TestWaitDrainsSearchBeforeStoresMayClose(t *testing.T) {
	service, _, search, _ := newTestService(t)
	preview, err := service.Preview(context.Background(), "collection", "年度预算")
	if err != nil {
		t.Fatal(err)
	}
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	search.search = func(ctx context.Context, _, _ string, _ int) ([]store.ChunkHit, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, ctx.Err()
	}
	result := make(chan error, 1)
	go func() { _, err := service.Execute(context.Background(), preview.PlanID); result <- err }()
	<-started
	service.Quiesce()
	<-canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait returned before search drained: %v", err)
	}
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("search was not canceled: %v", err)
	}
	if err := service.Wait(context.Background()); err != nil {
		t.Fatalf("Wait after drain: %v", err)
	}
}

func TestExecuteCancellationBeforeSearchDoesNotReadChunks(t *testing.T) {
	service, _, search, collections := newTestService(t)
	preview, err := service.Preview(context.Background(), "collection", "年度预算")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	collections.get = func(context.Context, string) (store.Collection, error) {
		cancel()
		return store.Collection{ID: "collection"}, nil
	}
	if _, err := service.Execute(ctx, preview.PlanID); !errors.Is(err, context.Canceled) {
		t.Fatalf("execute canceled before search: %v", err)
	}
	if search.calls.Load() != 0 {
		t.Fatal("canceled operation reached search")
	}
}
