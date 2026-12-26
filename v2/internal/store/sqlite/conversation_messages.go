package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type ConversationMessage struct {
	ID                    string
	ConversationID        string
	Ordinal               int
	Role                  string
	Status                MessageStatus
	Content               string
	ProviderConfigVersion int64
	ScopeCollectionID     *string
	LimitationCode        string
	ErrorCode             string
	CreatedAt             time.Time
	CompletedAt           *time.Time
	ReconcileAfter        *time.Time
	Sources               []AnswerSource
	Citations             []Citation
	Retrieval             *AnswerRetrieval
}

type ConversationMessagePage struct {
	Items        []ConversationMessage
	NextCursor   *HistoryCursor
	ContentBytes int
}

// ListConversationMessages returns oldest-first history for one conversation.
// The stable cursor is (created_at,id), the page has at most 50 rows, and its
// combined message, source, and display-title content is at most 512 KiB.
func (s *Store) ListConversationMessages(ctx context.Context, conversationID string, after *HistoryCursor, limit int) (ConversationMessagePage, error) {
	if err := validateIdentifier("conversation id", conversationID); err != nil {
		return ConversationMessagePage{}, err
	}
	if err := validateHistoryPage(after, limit); err != nil {
		return ConversationMessagePage{}, err
	}
	if ctx == nil {
		return ConversationMessagePage{}, errors.New("sqlite: nil context")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: begin message history read: %w", err)
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM conversations WHERE id = ?
	`, conversationID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ConversationMessagePage{}, ErrNotFound
	} else if err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: inspect conversation history: %w", err)
	}
	query := `
		SELECT m.id, m.conversation_id, m.ordinal, m.role, m.status, m.content,
			m.provider_config_version, COALESCE(ua.scope_collection_id, aa.scope_collection_id),
			m.limitation_code, m.error_code, m.created_at, m.completed_at, m.reconcile_after
		FROM conversation_messages AS m
		LEFT JOIN ask_requests AS ua ON ua.user_message_id = m.id
		LEFT JOIN ask_requests AS aa ON aa.answer_message_id = m.id
		WHERE m.conversation_id = ?`
	args := []any{conversationID}
	if after != nil {
		stamp := after.CreatedAt.UnixMicro()
		var cursorExists int
		if err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM conversation_messages
			WHERE conversation_id = ? AND id = ? AND created_at = ?
		`, conversationID, after.ID, stamp).Scan(&cursorExists); errors.Is(err, sql.ErrNoRows) {
			return ConversationMessagePage{}, ErrHistoryCursorInvalid
		} else if err != nil {
			return ConversationMessagePage{}, fmt.Errorf("sqlite: validate message cursor: %w", err)
		}
		query += ` AND (m.created_at > ? OR (m.created_at = ? AND m.id > ?))`
		args = append(args, stamp, stamp, after.ID)
	}
	query += ` ORDER BY m.created_at, m.id LIMIT ?`
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: list conversation messages: %w", err)
	}
	candidates := make([]ConversationMessage, 0, limit+1)
	for rows.Next() {
		message, err := scanConversationMessage(rows)
		if err != nil {
			_ = rows.Close()
			return ConversationMessagePage{}, fmt.Errorf("sqlite: scan conversation message: %w", err)
		}
		candidates = append(candidates, message)
	}
	if err := rows.Close(); err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: close conversation messages: %w", err)
	}
	if err := rows.Err(); err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: iterate conversation messages: %w", err)
	}

	page := ConversationMessagePage{Items: make([]ConversationMessage, 0, min(limit, len(candidates)))}
	more := len(candidates) > limit
	for index := 0; index < len(candidates) && index < limit; index++ {
		message := candidates[index]
		if message.Role == "assistant" {
			message.Retrieval, err = readAnswerRetrieval(ctx, tx, message.ID)
			if err != nil {
				return ConversationMessagePage{}, err
			}
			message.Sources, message.Citations, err = readAnswerEvidence(ctx, tx, message.ID)
			if err != nil {
				return ConversationMessagePage{}, err
			}
		}
		itemBytes := historyMessageBytes(message)
		if itemBytes > maxMessagePageBytes {
			return ConversationMessagePage{}, ErrHistoryItemTooLarge
		}
		if page.ContentBytes+itemBytes > maxMessagePageBytes && len(page.Items) != 0 {
			more = true
			break
		}
		page.Items = append(page.Items, message)
		page.ContentBytes += itemBytes
	}
	if more && len(page.Items) != 0 {
		last := page.Items[len(page.Items)-1]
		page.NextCursor = &HistoryCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	if err := tx.Commit(); err != nil {
		return ConversationMessagePage{}, fmt.Errorf("sqlite: finish message history read: %w", err)
	}
	return page, nil
}

func scanConversationMessage(row scanner) (ConversationMessage, error) {
	var message ConversationMessage
	var status string
	var providerVersion, completedAt, reconcileAfter sql.NullInt64
	var scope, limitation, errorCode sql.NullString
	var createdAt int64
	if err := row.Scan(&message.ID, &message.ConversationID, &message.Ordinal,
		&message.Role, &status, &message.Content, &providerVersion,
		&scope, &limitation, &errorCode, &createdAt, &completedAt, &reconcileAfter); err != nil {
		return ConversationMessage{}, err
	}
	message.Status = MessageStatus(status)
	message.ProviderConfigVersion = providerVersion.Int64
	message.LimitationCode = limitation.String
	message.ErrorCode = errorCode.String
	if scope.Valid {
		value := scope.String
		message.ScopeCollectionID = &value
	}
	message.CreatedAt = time.UnixMicro(createdAt).UTC()
	if completedAt.Valid {
		value := time.UnixMicro(completedAt.Int64).UTC()
		message.CompletedAt = &value
	}
	if reconcileAfter.Valid {
		value := time.UnixMicro(reconcileAfter.Int64).UTC()
		message.ReconcileAfter = &value
	}
	return message, nil
}

func historyMessageBytes(message ConversationMessage) int {
	total := len(message.ID) + len(message.ConversationID) + len(message.Role) +
		len(message.Status) + len(message.Content) + len(message.LimitationCode) + len(message.ErrorCode)
	if message.ScopeCollectionID != nil {
		total += len(*message.ScopeCollectionID)
	}
	if value := message.Retrieval; value != nil {
		total += len(value.PlanID) + len(value.SearchQuery) + len(value.PlannerProvider) +
			len(value.PlannerModel) + len(value.PlannerPromptSHA256)
	}
	for _, source := range message.Sources {
		total += len(source.ChunkID) + len(source.DocumentID) + len(source.RevisionID) +
			len(source.ContentHash) + len(source.DocumentTitle) + len(source.Content)
	}
	return total
}
