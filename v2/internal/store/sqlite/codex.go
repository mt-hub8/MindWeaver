package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// CodexTurn is a cursor, not a conversation. Session and Turn are opaque
// digests. Goal is a short, temporary title for a new task until Stop.
type CodexTurn struct {
	Session, Turn, Mode, Goal string
	Revision                  int64
}

// OpenCodexSession initializes an additive, hook-only table. Existing memory
// clients can keep using the same project database without a schema upgrade.
func (s *ContextStore) OpenCodexSession(ctx context.Context, session string, clear bool) (CodexTurn, error) {
	cur := CodexTurn{Session: session}
	if !ValidContextName(session) {
		return cur, ErrInvalidContext
	}
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS codex_sessions (
			session TEXT PRIMARY KEY, turn TEXT NOT NULL, mode TEXT NOT NULL, goal TEXT NOT NULL,
			revision INTEGER NOT NULL, updated_at INTEGER NOT NULL
		) STRICT`); err != nil {
			return err
		}
		now := s.store.nowMicros()
		if _, err := tx.ExecContext(ctx, `DELETE FROM codex_sessions WHERE updated_at < ? OR (mode <> '' AND updated_at < ?)`,
			now-(30*24*time.Hour).Microseconds(), now-(24*time.Hour).Microseconds()); err != nil {
			return err
		}
		if clear {
			_, err := tx.ExecContext(ctx, "DELETE FROM codex_sessions WHERE session=?", session)
			return err
		}
		return readCodexTurn(ctx, tx, &cur)
	})
	return cur, err
}

func readCodexTurn(ctx context.Context, tx *sql.Tx, c *CodexTurn) error {
	err := tx.QueryRowContext(ctx, "SELECT turn,mode,goal,revision FROM codex_sessions WHERE session=?", c.Session).
		Scan(&c.Turn, &c.Mode, &c.Goal, &c.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// BeginCodexTurn claims the next turn only if another hook has not advanced
// the cursor since the caller selected the task.
func (s *ContextStore) BeginCodexTurn(ctx context.Context, prev, next CodexTurn) error {
	if prev.Session != next.Session || !ValidContextName(next.Session) || !ValidContextName(next.Turn) ||
		next.Revision < 0 || next.Revision > maxContextVersion || (next.Goal != "" && !ValidContextText(next.Goal, 240)) {
		return ErrInvalidContext
	}
	return s.store.withTx(ctx, func(tx *sql.Tx) error {
		found := CodexTurn{Session: next.Session}
		if err := readCodexTurn(ctx, tx, &found); err != nil {
			return err
		}
		if found != prev || found.Turn == next.Turn {
			return ErrRevisionConflict
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO codex_sessions(session,turn,mode,goal,revision,updated_at)
			VALUES (?,?,?,?,?,?) ON CONFLICT(session) DO UPDATE SET turn=excluded.turn,mode=excluded.mode,
			goal=excluded.goal,revision=excluded.revision,updated_at=excluded.updated_at`,
			next.Session, next.Turn, next.Mode, next.Goal, next.Revision, s.store.nowMicros())
		return err
	})
}

// FinishCodexTurn consumes a matching pending turn once. The note and cursor
// advance atomically. An edited, deleted or recreated task must stay intact.
func (s *ContextStore) FinishCodexTurn(ctx context.Context, cur CodexTurn, entry *Entry, release bool) error {
	if cur.Turn == "" || cur.Mode == "" || (entry != nil && (entry.Kind != "handoff" || entry.Origin != "codex")) {
		return ErrInvalidContext
	}
	conflict := false
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		found := CodexTurn{Session: cur.Session}
		if err := readCodexTurn(ctx, tx, &found); err != nil {
			return err
		}
		if found != cur {
			return ErrRevisionConflict
		}
		revision := cur.Revision
		if entry != nil {
			err := s.saveEntry(ctx, tx, entry, revision)
			switch {
			case errors.Is(err, ErrRevisionConflict):
				conflict = true
				revision = 0
			case err != nil:
				return err
			default:
				revision = entry.Revision
			}
		}
		if release {
			revision = 0
		}
		_, err := tx.ExecContext(ctx, "UPDATE codex_sessions SET mode='',goal='',revision=?,updated_at=? WHERE session=?", revision, s.store.nowMicros(), cur.Session)
		return err
	})
	if err == nil && conflict {
		return ErrRevisionConflict
	}
	return err
}
