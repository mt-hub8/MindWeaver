package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
)

// ContextStore is deliberately separate from the single-owner document Vault.
// Each process opens only its configured project and serializes changes via WAL.
type ContextStore struct {
	store   *Store
	Project string
}

var ErrInvalidContext = errors.New("invalid project context")

const (
	ContextPageSize   = 20
	MaxContextName    = 100
	MaxContextText    = 4096
	MaxContextReply   = 16384
	maxContextVersion = 1<<53 - 1
)

func OpenContextStore(ctx context.Context, directory string) (*ContextStore, error) {
	if strings.TrimSpace(directory) == "" {
		return nil, ErrInvalidContext
	}
	dir, err := vault.PrepareLocalDirectory(directory)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "contexts.sqlite3")
	for attempt := 0; ; attempt++ {
		db, err := openDatabase(ctx, path, Options{Connections: 2}, migrateContexts)
		if err == nil {
			return &ContextStore{store: db, Project: filepath.Base(dir)}, nil
		}
		// Two newly launched clients can race on exclusive file creation
		// or the first WAL transition. No product write is retried here.
		if attempt >= 5 || (!errors.Is(err, os.ErrExist) && !IsRetryableContention(err)) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(10<<attempt) * time.Millisecond):
		}
	}
}

func (s *ContextStore) Close() error {
	if s == nil {
		return nil
	}
	return s.store.Close()
}

func migrateContexts(s *Store, ctx context.Context) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var app, version int
		if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if app == 0x4d574354 && version == 1 {
			return nil
		}
		var tables int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&tables); err != nil {
			return err
		}
		if app != 0 || version != 0 || tables != 0 {
			return errors.New("unrecognized project context database")
		}
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE context_entries (
				revision INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT UNIQUE NOT NULL CHECK(length(name) BETWEEN 1 AND 100),
				kind TEXT NOT NULL CHECK(kind IN ('note','constraint','decision','handoff','source')),
				content TEXT NOT NULL CHECK(length(content) BETWEEN 1 AND 4096),
				pinned INTEGER NOT NULL CHECK(pinned IN (0,1)),
				origin TEXT NOT NULL,
				updated_at INTEGER NOT NULL
			) STRICT;
			CREATE TABLE context_turns (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				session TEXT NOT NULL CHECK(length(session) BETWEEN 1 AND 100),
				question TEXT NOT NULL CHECK(length(question) BETWEEN 1 AND 4096),
				reply TEXT NOT NULL CHECK(length(reply) BETWEEN 1 AND 16384),
				origin TEXT NOT NULL,
				created_at INTEGER NOT NULL
			) STRICT;
			CREATE INDEX turns_session ON context_turns(session,id DESC);
			PRAGMA application_id=0x4d574354;
			PRAGMA user_version=1;`)
		return err
	})
}

type Entry struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Pinned    bool      `json:"pinned"`
	Revision  int64     `json:"revision"`
	Origin    string    `json:"origin"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Turn struct {
	Session   string    `json:"session"`
	ID        int64     `json:"id"`
	Question  string    `json:"question"`
	Reply     string    `json:"reply"`
	Origin    string    `json:"origin"`
	CreatedAt time.Time `json:"createdAt"`
}

type Session struct {
	Name     string `json:"name"`
	LastTurn int64  `json:"lastTurn"`
	Count    int    `json:"count"`
}

func ValidContextText(v string, n int) bool {
	return strings.TrimSpace(v) != "" && utf8.ValidString(v) && utf8.RuneCountInString(v) <= n && strings.IndexFunc(v, func(r rune) bool {
		return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
	}) < 0
}

func ValidContextName(v string) bool {
	return ValidContextText(v, MaxContextName) && strings.TrimSpace(v) == v && strings.IndexFunc(v, unicode.IsControl) < 0
}

// Replacing a row obtains a new monotonic revision. An old editor cannot
// overwrite a deleted and subsequently re-created name.
func (s *ContextStore) Save(ctx context.Context, entry Entry, expected int64) (Entry, error) {
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		return s.saveEntry(ctx, tx, &entry, expected)
	})
	return entry, err
}

func ValidContextKind(kind string) bool {
	switch kind {
	case "note", "constraint", "decision", "handoff", "source":
		return true
	}
	return false
}

func (s *ContextStore) saveEntry(ctx context.Context, tx *sql.Tx, entry *Entry, expected int64) error {
	if !ValidContextKind(entry.Kind) || !ValidContextName(entry.Name) || !ValidContextName(entry.Origin) || !ValidContextText(entry.Text, MaxContextText) || expected < 0 || expected > maxContextVersion {
		return ErrInvalidContext
	}
	var current Entry
	var updated int64
	err := tx.QueryRowContext(ctx, `SELECT revision,kind,content,pinned,origin,updated_at FROM context_entries WHERE name=?`, entry.Name).
		Scan(&current.Revision, &current.Kind, &current.Text, &current.Pinned, &current.Origin, &updated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && current.Kind == entry.Kind && current.Pinned == entry.Pinned && current.Text == entry.Text {
		entry.Revision, entry.UpdatedAt, entry.Origin = current.Revision, time.UnixMicro(updated).UTC(), current.Origin
		return nil
	}
	if current.Revision != expected {
		return ErrRevisionConflict
	}
	if expected > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM context_entries WHERE revision=?", expected); err != nil {
			return err
		}
	}
	now := s.store.nowMicros()
	entry.UpdatedAt = time.UnixMicro(now).UTC()
	return tx.QueryRowContext(ctx, `INSERT INTO context_entries (name,kind,content,pinned,origin,updated_at)
			VALUES (?,?,?,?,?,?) RETURNING revision`, entry.Name, entry.Kind, entry.Text, entry.Pinned, entry.Origin, now).Scan(&entry.Revision)
}

func (s *ContextStore) Forget(ctx context.Context, name string, expected int64) error {
	if !ValidContextName(name) || expected < 1 || expected > maxContextVersion {
		return ErrInvalidContext
	}
	result, err := s.store.db.ExecContext(ctx, "DELETE FROM context_entries WHERE name=? AND revision=?", name, expected)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrRevisionConflict
	}
	return err
}

// VisitEntries reads in reverse revision order without materializing the
// project in memory. Filter before decoding note bodies. An empty kinds list
// matches all entries. The callback may stop after one page.
func (s *ContextStore) VisitEntries(ctx context.Context, before int64, kinds []string, visit func(Entry) bool) error {
	if before < 0 || before > maxContextVersion {
		return ErrInvalidContext
	}
	if before == 0 {
		before = maxContextVersion
	}
	query := "SELECT name,kind,content,pinned,revision,origin,updated_at FROM context_entries WHERE revision<?"
	args := []any{before}
	if len(kinds) > 0 {
		for _, kind := range kinds {
			if !ValidContextKind(kind) {
				return ErrInvalidContext
			}
			args = append(args, kind)
		}
		query += " AND kind IN (?" + strings.Repeat(",?", len(kinds)-1) + ")"
	}
	rows, err := s.store.db.QueryContext(ctx, query+" ORDER BY revision DESC", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var ts int64
		if err := rows.Scan(&e.Name, &e.Kind, &e.Text, &e.Pinned, &e.Revision, &e.Origin, &ts); err != nil {
			return err
		}
		e.UpdatedAt = time.UnixMicro(ts).UTC()
		if !visit(e) {
			break
		}
	}
	return rows.Err()
}

func (s *ContextStore) Sessions(ctx context.Context, before int64) ([]Session, error) {
	if before < 0 || before > maxContextVersion {
		return nil, ErrInvalidContext
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT session,max(id),count(*) FROM context_turns GROUP BY session
		HAVING (?=0 OR max(id)<?) ORDER BY max(id) DESC LIMIT ?`, before, before, ContextPageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.Name, &session.LastTurn, &session.Count); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}

// Turns returns the newest first. Session names are always bound parameters.
func (s *ContextStore) Turns(ctx context.Context, session string, before int64, limit int) ([]Turn, error) {
	if !ValidContextName(session) || before < 0 || before > maxContextVersion || limit < 1 || limit > ContextPageSize+1 {
		return nil, ErrInvalidContext
	}
	if before == 0 {
		before = maxContextVersion
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT id,question,reply,origin,created_at FROM context_turns
		WHERE session=? AND id<? ORDER BY id DESC LIMIT ?`, session, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Turn{}
	for rows.Next() {
		t := Turn{Session: session}
		var ts int64
		if err := rows.Scan(&t.ID, &t.Question, &t.Reply, &t.Origin, &ts); err != nil {
			return nil, err
		}
		t.CreatedAt = time.UnixMicro(ts).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *ContextStore) changeSession(ctx context.Context, session string, expected int64, fn func(*sql.Tx) error) error {
	if !ValidContextName(session) || expected < 0 || expected > maxContextVersion {
		return ErrInvalidContext
	}
	return s.store.withTx(ctx, func(tx *sql.Tx) error {
		var last int64
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM context_turns WHERE session=?", session).Scan(&last); err != nil {
			return err
		}
		if last != expected {
			return ErrRevisionConflict
		}
		return fn(tx)
	})
}

func (s *ContextStore) Append(ctx context.Context, t Turn, expected int64) (Turn, error) {
	if !ValidContextName(t.Origin) || !ValidContextText(t.Question, MaxContextText) || !ValidContextText(t.Reply, MaxContextReply) {
		return Turn{}, ErrInvalidContext
	}
	err := s.changeSession(ctx, t.Session, expected, func(tx *sql.Tx) error {
		now := s.store.nowMicros()
		t.CreatedAt = time.UnixMicro(now).UTC()
		return tx.QueryRowContext(ctx, `INSERT INTO context_turns (session,question,reply,origin,created_at)
			VALUES (?,?,?,?,?) RETURNING id`, t.Session, t.Question, t.Reply, t.Origin, now).Scan(&t.ID)
	})
	return t, err
}

func (s *ContextStore) Clear(ctx context.Context, session string, expected int64) error {
	if expected < 1 {
		return ErrInvalidContext
	}
	return s.changeSession(ctx, session, expected, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM context_turns WHERE session=?", session)
		return err
	})
}
