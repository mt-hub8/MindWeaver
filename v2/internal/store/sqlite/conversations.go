package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Conversation uses one optimistic revision per accepted Ask pair. This is a
// browser concurrency root, not a message-count approximation.
type Conversation struct {
	ID              string
	Title           string
	Revision        int64
	PendingAnswer   bool
	PendingAnswerID *string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// HistoryCursor is an exact stable database key. Conversation pages sort it
// descending; message pages sort it ascending.
type HistoryCursor struct {
	CreatedAt time.Time
	ID        string
}

type ConversationPage struct {
	Items      []Conversation
	NextCursor *HistoryCursor
}

func (s *Store) CreateConversation(ctx context.Context, id, title string) (Conversation, error) {
	if err := validateIdentifier("conversation id", id); err != nil {
		return Conversation{}, err
	}
	if !validDisplayText(title, maxConversationTitle) {
		return Conversation{}, fmt.Errorf("sqlite: conversation title must contain 1 to %d UTF-8 bytes", maxConversationTitle)
	}
	now := s.nowMicros()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO conversations(id, title, revision, created_at, updated_at)
		VALUES (?, ?, 0, ?, ?)
	`, id, title, now, now); err != nil {
		return Conversation{}, fmt.Errorf("sqlite: create conversation: %w", err)
	}
	stamp := time.UnixMicro(now).UTC()
	return Conversation{ID: id, Title: title, Revision: 0, CreatedAt: stamp, UpdatedAt: stamp}, nil
}

// CreateConversationIdempotent creates the caller-derived conversation
// identity once. Reusing that identity with the same title returns the
// original row; reusing it for a different title is a conflict.
func (s *Store) CreateConversationIdempotent(ctx context.Context, id, title string) (Conversation, bool, error) {
	if err := validateIdentifier("conversation id", id); err != nil {
		return Conversation{}, false, err
	}
	if !validDisplayText(title, maxConversationTitle) {
		return Conversation{}, false, fmt.Errorf("sqlite: conversation title must contain 1 to %d UTF-8 bytes", maxConversationTitle)
	}
	var conversation Conversation
	created := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		now := s.nowMicros()
		result, err := tx.ExecContext(ctx, `
			INSERT INTO conversations(id, title, revision, created_at, updated_at)
			VALUES (?, ?, 0, ?, ?)
			ON CONFLICT(id) DO NOTHING
		`, id, title, now, now)
		if err != nil {
			return fmt.Errorf("create idempotent conversation: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count idempotent conversation creation: %w", err)
		}
		created = count == 1
		var createdAt, updatedAt int64
		var pendingAnswerID sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT c.id, c.title, c.revision, c.created_at, c.updated_at,
				(SELECT m.id FROM conversation_messages AS m
					WHERE m.conversation_id = c.id AND m.role = 'assistant' AND m.status = 'pending'
					ORDER BY m.created_at, m.id LIMIT 1)
			FROM conversations AS c WHERE c.id = ?
		`, id).Scan(&conversation.ID, &conversation.Title, &conversation.Revision, &createdAt, &updatedAt, &pendingAnswerID); err != nil {
			return fmt.Errorf("read idempotent conversation: %w", err)
		}
		if conversation.Title != title {
			return ErrConversationIdempotency
		}
		conversation.CreatedAt = time.UnixMicro(createdAt).UTC()
		conversation.UpdatedAt = time.UnixMicro(updatedAt).UTC()
		setPendingAnswerProjection(&conversation, pendingAnswerID)
		return nil
	})
	if err != nil {
		return Conversation{}, false, err
	}
	return conversation, created, nil
}

func (s *Store) GetConversation(ctx context.Context, id string) (Conversation, error) {
	if err := validateIdentifier("conversation id", id); err != nil {
		return Conversation{}, err
	}
	var conversation Conversation
	var createdAt, updatedAt int64
	var pendingAnswerID sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT c.id, c.title, c.revision, c.created_at, c.updated_at,
			(SELECT m.id FROM conversation_messages AS m
				WHERE m.conversation_id = c.id AND m.role = 'assistant' AND m.status = 'pending'
				ORDER BY m.created_at, m.id LIMIT 1)
		FROM conversations AS c WHERE c.id = ?
	`, id).Scan(&conversation.ID, &conversation.Title, &conversation.Revision, &createdAt, &updatedAt, &pendingAnswerID)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, fmt.Errorf("sqlite: get conversation: %w", err)
	}
	conversation.CreatedAt = time.UnixMicro(createdAt).UTC()
	conversation.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	setPendingAnswerProjection(&conversation, pendingAnswerID)
	return conversation, nil
}

// ListConversations returns a bounded newest-first page ordered by the stable
// tuple (created_at, id). Titles cap the page's user-content payload at 50 KiB.
func (s *Store) ListConversations(ctx context.Context, after *HistoryCursor, limit int) (ConversationPage, error) {
	if err := validateHistoryPage(after, limit); err != nil {
		return ConversationPage{}, err
	}
	if ctx == nil {
		return ConversationPage{}, errors.New("sqlite: nil context")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConversationPage{}, fmt.Errorf("sqlite: begin conversation history read: %w", err)
	}
	defer tx.Rollback()
	query := `
		SELECT c.id, c.title, c.revision, c.created_at, c.updated_at,
			(SELECT m.id FROM conversation_messages AS m
				WHERE m.conversation_id = c.id AND m.role = 'assistant' AND m.status = 'pending'
				ORDER BY m.created_at, m.id LIMIT 1)
		FROM conversations AS c`
	args := make([]any, 0, 4)
	if after != nil {
		stamp := after.CreatedAt.UnixMicro()
		var cursorExists int
		if err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM conversations WHERE id = ? AND created_at = ?
		`, after.ID, stamp).Scan(&cursorExists); errors.Is(err, sql.ErrNoRows) {
			return ConversationPage{}, ErrHistoryCursorInvalid
		} else if err != nil {
			return ConversationPage{}, fmt.Errorf("sqlite: validate conversation cursor: %w", err)
		}
		query += ` WHERE created_at < ? OR (created_at = ? AND id < ?)`
		args = append(args, stamp, stamp, after.ID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ConversationPage{}, fmt.Errorf("sqlite: list conversations: %w", err)
	}
	items := make([]Conversation, 0, limit+1)
	for rows.Next() {
		conversation, err := scanConversation(rows)
		if err != nil {
			_ = rows.Close()
			return ConversationPage{}, fmt.Errorf("sqlite: scan conversation page: %w", err)
		}
		items = append(items, conversation)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return ConversationPage{}, fmt.Errorf("sqlite: iterate conversation page: %w", err)
	}
	if err := rows.Close(); err != nil {
		return ConversationPage{}, fmt.Errorf("sqlite: close conversation page: %w", err)
	}
	page := ConversationPage{Items: items}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = &HistoryCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	if err := tx.Commit(); err != nil {
		return ConversationPage{}, fmt.Errorf("sqlite: finish conversation history read: %w", err)
	}
	return page, nil
}

func scanConversation(row scanner) (Conversation, error) {
	var conversation Conversation
	var createdAt, updatedAt int64
	var pendingAnswerID sql.NullString
	if err := row.Scan(&conversation.ID, &conversation.Title, &conversation.Revision, &createdAt, &updatedAt, &pendingAnswerID); err != nil {
		return Conversation{}, err
	}
	conversation.CreatedAt = time.UnixMicro(createdAt).UTC()
	conversation.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	setPendingAnswerProjection(&conversation, pendingAnswerID)
	return conversation, nil
}

func setPendingAnswerProjection(conversation *Conversation, pending sql.NullString) {
	conversation.PendingAnswer = pending.Valid
	conversation.PendingAnswerID = nil
	if pending.Valid {
		value := pending.String
		conversation.PendingAnswerID = &value
	}
}

// DeleteConversation is the explicit user action that removes a conversation,
// its Ask pairs, frozen sources, and citations. Missing is an idempotent
// deleted=false result; a present but stale revision is a conflict. This is the
// only safe way to release answer provenance before retrying document purge.
func (s *Store) DeleteConversation(ctx context.Context, id string, expectedRevision int64) (bool, error) {
	if err := validateIdentifier("conversation id", id); err != nil {
		return false, err
	}
	if expectedRevision < 0 {
		return false, errors.New("sqlite: expected conversation revision must not be negative")
	}
	deleted := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var currentRevision int64
		err := tx.QueryRowContext(ctx, `
			SELECT revision FROM conversations WHERE id = ?
		`, id).Scan(&currentRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read conversation before deletion: %w", err)
		}
		if currentRevision != expectedRevision {
			return ErrConversationRevision
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `
			SELECT count(*) FROM conversation_messages
			WHERE conversation_id = ? AND role = 'assistant' AND status = 'pending'
		`, id).Scan(&pending); err != nil {
			return fmt.Errorf("inspect pending answers before conversation deletion: %w", err)
		}
		if pending != 0 {
			return ErrConversationBusy
		}
		result, err := tx.ExecContext(ctx, `
			DELETE FROM conversations WHERE id = ? AND revision = ?
		`, id, expectedRevision)
		if err != nil {
			return fmt.Errorf("delete conversation: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count deleted conversations: %w", err)
		}
		if count != 1 {
			return ErrConversationRevision
		}
		deleted = true
		return nil
	})
	return deleted, err
}

func validateHistoryPage(after *HistoryCursor, limit int) error {
	if limit < 1 || limit > maxHistoryPageSize {
		return fmt.Errorf("sqlite: history page limit must be between 1 and %d", maxHistoryPageSize)
	}
	if after == nil {
		return nil
	}
	if err := validateIdentifier("history cursor id", after.ID); err != nil {
		return err
	}
	if after.CreatedAt.Before(time.Unix(0, 0)) || after.CreatedAt.Nanosecond()%1_000 != 0 {
		return errors.New("sqlite: history cursor time must be a non-negative exact microsecond")
	}
	return nil
}
