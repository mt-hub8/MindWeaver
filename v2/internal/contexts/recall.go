package contexts

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

const (
	MinRecallChars     = 256
	DefaultRecallChars = 6000
	MaxRecallChars     = 12000
	maxRecallEntries   = 12
	maxRecallTurns     = 6
	maxQueryTerms      = 32
)

type RecallRequest struct {
	Query    string `json:"query"`
	Session  string `json:"session"`
	MaxChars int    `json:"maxChars"`
}

type Bundle struct {
	Project   string        `json:"project"`
	Entries   []store.Entry `json:"entries"`
	Turns     []store.Turn  `json:"turns"`
	LastTurn  int64         `json:"lastTurn"`
	Truncated bool          `json:"truncated"`
}

// Match literal phrases, words/identifiers and adjacent Han characters.
// Repeating a term cannot increase its score. No text leaves this process.
func terms(q string) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(term string) {
		if len(out) < maxQueryTerms && len(term) > 1 && !seen[term] {
			seen[term] = true
			out = append(out, term)
		}
	}
	var last rune
	var word strings.Builder
	for _, r := range q + " " {
		if unicode.Is(unicode.Han, r) {
			if last != 0 {
				add(string([]rune{last, r}))
			}
			last = r
		} else {
			last = 0
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				word.WriteRune(r)
				continue
			}
		}
		if word.Len() > 0 {
			add(word.String())
			word.Reset()
		}
	}
	return out
}

func relevance(e store.Entry, q string, keys []string) int {
	score := 0
	if e.Pinned {
		score = 1000
	}
	if q == "" {
		return score + 1
	}
	name, text := strings.ToLower(e.Name), strings.ToLower(e.Text)
	if strings.Contains(name, q) {
		score += 200
	}
	if strings.Contains(text, q) {
		score += 100
	}
	for _, k := range keys {
		if strings.Contains(name, k) {
			score += 4
		}
		if strings.Contains(text, k) {
			score++
		}
	}
	return score
}

type rankedEntry struct {
	entry store.Entry
	score int
}

// Entries arrive newest first. Stable insertion preserves that order for ties.
// One spare slot lets us detect an omitted result without retaining all matches.
func (s Service) rankedEntries(ctx context.Context, query string, kinds []string) ([]rankedEntry, bool, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	keys := terms(q)
	truncated := false
	best := make([]rankedEntry, 0, maxRecallEntries+1)
	err := s.DB.VisitEntries(ctx, 0, kinds, func(e store.Entry) bool {
		score := relevance(e, q, keys)
		if score == 0 {
			return true
		}
		at := len(best)
		for at > 0 && best[at-1].score < score {
			at--
		}
		best = slices.Insert(best, at, rankedEntry{e, score})
		if len(best) > maxRecallEntries {
			best = best[:maxRecallEntries]
			truncated = true
		}
		return true
	})
	return best, truncated, err
}

// RelatedRules reserves a separate, small budget for the decisions and
// constraints accompanying a task. Never split a saved rule in half.
func (s Service) RelatedRules(ctx context.Context, task string) ([]store.Entry, error) {
	best, _, err := s.rankedEntries(ctx, task, []string{"constraint", "decision"})
	var rules []store.Entry
	budget := 1500
	for _, match := range best {
		e := match.entry
		cost := utf8.RuneCountInString(e.Text) + utf8.RuneCountInString(e.Name)
		if cost <= budget {
			budget -= cost
			rules = append(rules, e)
			if len(rules) == 3 {
				break
			}
		}
	}
	return rules, err
}

// Recall caps both the candidate set and the payload. Keep complete dialogue
// pairs and never silently cut a saved decision in half.
func (s Service) Recall(ctx context.Context, in RecallRequest) (Bundle, error) {
	out := Bundle{Project: s.DB.Project, Entries: []store.Entry{}, Turns: []store.Turn{}}
	budget := in.MaxChars
	if budget == 0 {
		budget = DefaultRecallChars
	}
	if budget < MinRecallChars || budget > MaxRecallChars || (in.Query != "" && !store.ValidContextText(in.Query, store.MaxContextText)) {
		return out, store.ErrInvalidContext
	}
	best, truncated, err := s.rankedEntries(ctx, in.Query, nil)
	out.Truncated = truncated
	if err != nil {
		return out, err
	}
	var history []store.Turn
	if in.Session != "" {
		history, err = s.DB.Turns(ctx, in.Session, 0, maxRecallTurns+1)
		if err != nil {
			return out, err
		}
		if len(history) > 0 {
			out.LastTurn = history[0].ID
		}
	}
	// Reserve half for the latest dialogue when possible. Give unused space
	// back to project notes, then fill any remainder with older turns.
	takeTurns := func(limit int) {
		for len(out.Turns) < min(len(history), maxRecallTurns) {
			t := history[len(out.Turns)]
			cost := utf8.RuneCountInString(t.Question) + utf8.RuneCountInString(t.Reply)
			if cost > limit {
				break
			}
			out.Turns = append(out.Turns, t)
			limit -= cost
			budget -= cost
		}
	}
	takeTurns(budget / 2)
	for _, m := range best {
		cost := utf8.RuneCountInString(m.entry.Text) + utf8.RuneCountInString(m.entry.Name)
		if cost > budget {
			out.Truncated = true
			continue
		}
		out.Entries = append(out.Entries, m.entry)
		budget -= cost
	}
	takeTurns(budget)
	slices.Reverse(out.Turns)
	out.Truncated = out.Truncated || len(out.Turns) < len(history)
	return out, nil
}
