package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func TestQuestionPlanBindsOriginalInputAndResolvesWithoutSearch(t *testing.T) {
	p := &testPlanner{}
	p.version.Store(1)
	p.plan = func(context.Context, string) (GeneratedPlan, error) {
		return GeneratedPlan{
			Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: "model", Provider: "ollama",
			PromptVersion: QuestionPromptVersion, PromptSHA256: QuestionPromptSHA256(),
		}, nil
	}
	search := &testSearch{}
	s, err := NewQuestionService(p, search, &testCollections{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Quiesce)
	now := time.Now()
	s.now = func() time.Time { return now }
	for _, question := range []string{"预算", strings.Repeat("问", 342)} {
		if _, err := s.Preview(t.Context(), "scope", question); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid question %v", err)
		}
	}
	if p.calls.Load() != 0 {
		t.Fatal("invalid inputs called planner")
	}
	plan, err := s.Preview(t.Context(), "scope", " 年度预算由谁批准？ ")
	if err != nil {
		t.Fatal(err)
	}
	plan.CollectionID = "foreign"
	plan.SearchQuery = "wrong"
	resolved, err := s.ResolveQuestionPlan(t.Context(), plan.PlanID, "年度预算由谁批准？")
	if err != nil || resolved.CollectionID != "scope" || resolved.SearchQuery != "年度预算" || search.calls.Load() != 0 {
		t.Fatalf("resolve %#v %v", resolved, err)
	}
	if _, err := s.ResolveQuestionPlan(t.Context(), plan.PlanID, "年度预算是多少？"); !errors.Is(err, ErrQuestionChanged) {
		t.Fatalf("changed question %v", err)
	}
	p.version.Store(2)
	if _, err := s.ResolveQuestionPlan(t.Context(), plan.PlanID, "年度预算由谁批准？"); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("config change %v", err)
	}
	p.version.Store(1)
	now = now.Add(planTTL)
	if _, err := s.ResolveQuestionPlan(t.Context(), plan.PlanID, "年度预算由谁批准？"); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("expired %v", err)
	}
	if len(s.questionHashes) != 0 {
		t.Fatal("expired question binding retained")
	}
}

func TestQuestionPlanExpiresWhileResolvingCollection(t *testing.T) {
	p := &testPlanner{}
	p.version.Store(1)
	p.plan = func(context.Context, string) (GeneratedPlan, error) {
		return GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1,
			Provider: "ollama", Model: "model", PromptVersion: QuestionPromptVersion, PromptSHA256: QuestionPromptSHA256()}, nil
	}
	collections := &testCollections{}
	search := &testSearch{}
	s, err := NewQuestionService(p, search, collections)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Quiesce)
	now := time.Now()
	s.now = func() time.Time { return now }
	plan, err := s.Preview(t.Context(), "scope", "年度预算由谁批准？")
	if err != nil {
		t.Fatal(err)
	}
	collections.get = func(context.Context, string) (store.Collection, error) {
		now = plan.ExpiresAt
		return store.Collection{ID: "scope", Revision: 1}, nil
	}
	if _, err := s.ResolveQuestionPlan(t.Context(), plan.PlanID, "年度预算由谁批准？"); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("accepted plan after I/O crossed expiry: %v", err)
	}
	if search.calls.Load() != 0 {
		t.Fatal("expired plan performed retrieval")
	}
}

func TestQuestionPlannerCannotInventNoncontiguousQueryOrUseLegacyIdentity(t *testing.T) {
	for _, kind := range []string{"query", "identity"} {
		t.Run(kind, func(t *testing.T) {
			p := &testPlanner{}
			p.version.Store(1)
			p.plan = func(context.Context, string) (GeneratedPlan, error) {
				g := GeneratedPlan{Plan: Plan{Action: ActionSearchCollection, SearchQuery: "年度预算"}, ProviderConfigVersion: 1, Model: "model", Provider: "ollama", PromptVersion: QuestionPromptVersion, PromptSHA256: QuestionPromptSHA256()}
				if kind == "query" {
					g.Plan.SearchQuery = "年度预算批准"
				} else {
					g.PromptVersion = PromptVersion
					g.PromptSHA256 = PromptSHA256()
				}
				return g, nil
			}
			s, err := NewQuestionService(p, &testSearch{}, &testCollections{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Quiesce()
			if _, err := s.Preview(t.Context(), "scope", "年度预算由谁批准？"); !errors.Is(err, ErrInvalidPlan) {
				t.Fatalf("plan allowed: %v", err)
			}
		})
	}
}
