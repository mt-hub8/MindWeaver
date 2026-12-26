// Package contexts implements project memory and multi-turn dialogue shared by
// the local UI and MCP clients. No method accepts a path or a project override.
package contexts

import (
	"context"
	"slices"
	"strings"

	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

type Service struct {
	DB     *store.ContextStore
	Origin string
	Model  func(context.Context) (ollama.Options, error)
}

type SaveRequest struct {
	Name             string `json:"name"`
	Kind             string `json:"kind"`
	Text             string `json:"text"`
	Pinned           *bool  `json:"pinned"`
	ExpectedRevision *int64 `json:"expectedRevision"`
}

type DeleteRequest struct {
	Name             string `json:"name"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

type ListRequest struct {
	Query  string `json:"query"`
	Kind   string `json:"kind"`
	Before int64  `json:"before"`
}

type ListResult struct {
	Project string        `json:"project"`
	Entries []store.Entry `json:"entries"`
	Next    int64         `json:"next"`
}

type PageRequest struct {
	Before int64 `json:"before"`
}

type SessionResult struct {
	Sessions []store.Session `json:"sessions"`
	Next     int64           `json:"next"`
}

type HistoryRequest struct {
	Session string `json:"session"`
	Before  int64  `json:"before"`
}

type HistoryResult struct {
	Turns []store.Turn `json:"turns"`
	Next  int64        `json:"next"`
}

type AppendRequest struct {
	Session      string `json:"session"`
	ExpectedTurn *int64 `json:"expectedTurn"`
	Question     string `json:"question"`
	Reply        string `json:"reply"`
}

type ClearRequest struct {
	Session      string `json:"session"`
	ExpectedTurn int64  `json:"expectedTurn"`
}

type Deleted struct {
	Deleted bool `json:"deleted"`
}

func (s Service) Save(ctx context.Context, in SaveRequest) (store.Entry, error) {
	if in.ExpectedRevision == nil || in.Pinned == nil {
		return store.Entry{}, store.ErrInvalidContext
	}
	return s.DB.Save(ctx, store.Entry{Name: in.Name, Kind: in.Kind, Text: in.Text, Pinned: *in.Pinned, Origin: s.Origin}, *in.ExpectedRevision)
}

func (s Service) Forget(ctx context.Context, in DeleteRequest) (Deleted, error) {
	err := s.DB.Forget(ctx, in.Name, in.ExpectedRevision)
	return Deleted{err == nil}, err
}

func (s Service) List(ctx context.Context, in ListRequest) (ListResult, error) {
	out := ListResult{Project: s.DB.Project, Entries: []store.Entry{}}
	if in.Query != "" && !store.ValidContextText(in.Query, store.MaxContextText) {
		return out, store.ErrInvalidContext
	}
	q := strings.ToLower(strings.TrimSpace(in.Query))
	var kinds []string
	if in.Kind != "" {
		kinds = []string{in.Kind}
	}
	err := s.DB.VisitEntries(ctx, in.Before, kinds, func(e store.Entry) bool {
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) && !strings.Contains(strings.ToLower(e.Text), q) {
			return true
		}
		if len(out.Entries) == store.ContextPageSize {
			out.Next = out.Entries[len(out.Entries)-1].Revision
			return false
		}
		out.Entries = append(out.Entries, e)
		return true
	})
	return out, err
}

func (s Service) Sessions(ctx context.Context, in PageRequest) (SessionResult, error) {
	rows, err := s.DB.Sessions(ctx, in.Before)
	out := SessionResult{Sessions: rows}
	if len(rows) > store.ContextPageSize {
		out.Sessions = rows[:store.ContextPageSize]
		out.Next = out.Sessions[len(out.Sessions)-1].LastTurn
	}
	return out, err
}

func (s Service) History(ctx context.Context, in HistoryRequest) (HistoryResult, error) {
	rows, err := s.DB.Turns(ctx, in.Session, in.Before, store.ContextPageSize+1)
	out := HistoryResult{Turns: rows}
	if len(rows) > store.ContextPageSize {
		out.Turns = rows[:store.ContextPageSize]
		out.Next = out.Turns[len(out.Turns)-1].ID
	}
	slices.Reverse(out.Turns)
	return out, err
}

func (s Service) Append(ctx context.Context, in AppendRequest) (store.Turn, error) {
	if in.ExpectedTurn == nil {
		return store.Turn{}, store.ErrInvalidContext
	}
	return s.DB.Append(ctx, store.Turn{Session: in.Session, Question: in.Question, Reply: in.Reply, Origin: s.Origin}, *in.ExpectedTurn)
}

func (s Service) Clear(ctx context.Context, in ClearRequest) (Deleted, error) {
	err := s.DB.Clear(ctx, in.Session, in.ExpectedTurn)
	return Deleted{err == nil}, err
}
