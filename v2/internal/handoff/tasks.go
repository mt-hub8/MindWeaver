// Package handoff selects unfinished project tasks and records bounded local
// checkpoints from Codex lifecycle events. It never reads a transcript.
package handoff

import (
	"context"
	"strings"

	"github.com/mt-hub8/MindWeaver/v2/internal/contexts"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

const (
	active     = "进行中"
	blocked    = "阻塞"
	done       = "已完成"
	maxChoices = 6
)

type Service struct {
	DB *store.ContextStore
}

type Request struct {
	Task string `json:"task"`
}

type Choice struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type Result struct {
	Project string        `json:"project"`
	Task    *store.Entry  `json:"task,omitempty"`
	Choices []Choice      `json:"choices,omitempty"`
	More    bool          `json:"more,omitempty"`
	Rules   []store.Entry `json:"rules,omitempty"`
}

func title(name string) string {
	return strings.TrimSpace(strings.TrimPrefix(name, "交接/"))
}

func status(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	rest, ok := label(line, "状态", "status")
	if !ok {
		return active
	}
	switch strings.ToLower(strings.TrimRight(rest, "。.!！")) {
	case done, "完成", "已结束", "done", "completed", "complete", "closed", "已取消", "cancelled", "canceled":
		return done
	case blocked, "等待", "受阻", "blocked", "waiting":
		return blocked
	}
	return active
}

// Resume looks beyond the normal recall and page limits. An exact name wins
// over a substring. Never break an ambiguous tie by recency.
func (s Service) Resume(ctx context.Context, in Request) (Result, error) {
	if in.Task != "" && !store.ValidContextName(in.Task) {
		return Result{}, store.ErrInvalidContext
	}
	return s.selectTask(ctx, in.Task, 0)
}

func (s Service) selectTask(ctx context.Context, hint string, revision int64) (Result, error) {
	out := Result{Project: s.DB.Project}
	var err error
	if revision != 0 {
		out.Task, err = s.byRevision(ctx, revision)
		if out.Task != nil && status(out.Task.Text) == done {
			out.Task = nil
		}
	} else {
		err = s.match(ctx, hint, &out)
	}
	if err == nil && out.Task != nil {
		out.Rules, err = (contexts.Service{DB: s.DB}).RelatedRules(ctx, title(out.Task.Name)+" "+field(out.Task.Text, "目标"))
	}
	return out, err
}

func (s Service) match(ctx context.Context, hint string, out *Result) error {
	q := strings.ToLower(title(hint))
	var first *store.Entry
	exact := false
	err := s.DB.VisitEntries(ctx, 0, []string{"handoff"}, func(e store.Entry) bool {
		state := status(e.Text)
		if state == done {
			return true
		}
		name := strings.ToLower(title(e.Name))
		if e.Name == hint {
			// Full stored names are unique, even if short titles coincide.
			first = &e
			out.Choices = nil
			out.More = false
			return false
		}
		if !strings.Contains(name, q) || (exact && name != q) {
			return true
		}
		if !exact && q != "" && name == q {
			exact = true
			first = nil
			out.Choices = nil
			out.More = false
		}
		if len(out.Choices) == maxChoices {
			out.More = true
			return q != ""
		}
		if first == nil {
			first = &e
		}
		out.Choices = append(out.Choices, Choice{e.Name, state})
		return true
	})
	if err == nil && len(out.Choices) <= 1 {
		out.Task = first
		out.Choices = nil
	}
	return err
}

func (s Service) byRevision(ctx context.Context, rev int64) (*store.Entry, error) {
	var task *store.Entry
	if rev == 0 {
		return nil, nil
	}
	err := s.DB.VisitEntries(ctx, rev+1, []string{"handoff"}, func(e store.Entry) bool {
		if e.Revision == rev {
			task = &e
		}
		return false
	})
	return task, err
}
