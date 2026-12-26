package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxOllamaEndpointBytes   = 2048
	maxOllamaModelBytes      = 255
	maxConversationTitle     = 1024
	maxAskQuestionBytes      = 1024
	maxAnswerBytes           = 256 << 10
	maxAnswerSources         = 8
	maxAnswerSourceBytes     = 48 << 10
	maxAnswerCitations       = 100
	answerReconcileGrace     = 30 * time.Second
	maxHistoryPageSize       = 50
	maxMessagePageBytes      = 512 << 10
	maxPendingReconcileBatch = 100

	// These are controlled product strings. Provider output is never persisted
	// when a call fails or its citations cannot be structurally verified.
	OutcomeUncertainText = "应用上次中断时无法确认模型调用结果；为避免重复调用，本次回答已停止。"
	SourceChangedText    = "回答生成期间资料范围发生变化，本次回答未发布。"
)

var (
	ErrConversationRevision    = errors.New("sqlite: conversation revision conflict")
	ErrConversationIdempotency = errors.New("sqlite: conversation idempotency key was already used for a different title")
	ErrConversationBusy        = errors.New("sqlite: conversation has a pending answer")
	ErrProviderConfigRevision  = errors.New("sqlite: Ollama configuration revision conflict")
	ErrAskIdempotency          = errors.New("sqlite: ask idempotency key was already used for a different request")
	ErrOllamaNotConfigured     = errors.New("sqlite: Ollama is not configured")
	ErrAnswerNotPending        = errors.New("sqlite: answer is not pending")
	ErrAnswerSourceChanged     = errors.New("sqlite: answer source changed or left scope")
	ErrInvalidCitation         = errors.New("sqlite: citation does not reference a supplied source")
	ErrHistoryItemTooLarge     = errors.New("sqlite: history item exceeds response content limit")
	ErrHistoryCursorInvalid    = errors.New("sqlite: history cursor does not identify an item in scope")
)

// MessageStatus is the small durable state machine for a user-visible Ask.
type MessageStatus string

const (
	MessagePending   MessageStatus = "pending"
	MessageCompleted MessageStatus = "completed"
	MessageRefused   MessageStatus = "refused"
	MessageFailed    MessageStatus = "failed"
)

// AnswerSource is the exact ordered source identity frozen before provider I/O.
// Content is intentionally not duplicated into the answer tables.
type AnswerSource struct {
	Position      int
	ChunkID       string
	DocumentID    string
	RevisionID    string
	ChunkOrdinal  int
	ContentHash   string
	DocumentTitle string
	// Content is joined from the authoritative chunks table when an answer is
	// read. It is never duplicated into answer_sources.
	Content string
}

type Citation struct {
	Occurrence int
	Position   int
}

type Answer struct {
	ID                    string
	ConversationID        string
	ConversationRevision  int64
	Question              string
	Status                MessageStatus
	Content               string
	ProviderConfigVersion int64
	ScopeCollectionID     *string
	LimitationCode        string
	ErrorCode             string
	CreatedAt             time.Time
	CompletedAt           *time.Time
	ReconcileAfter        time.Time
	Sources               []AnswerSource
	Citations             []Citation
	Retrieval             *AnswerRetrieval
}

// CompleteAnswer atomically revalidates the frozen source set, records only
// citations to that set, and publishes the answer. A lifecycle/scope change is
// itself durably terminal and returns ErrAnswerSourceChanged to the caller.
func (s *Store) CompleteAnswer(ctx context.Context, answerID, content string, citationPositions []int) error {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return err
	}
	if !validAnswerText(content) {
		return fmt.Errorf("sqlite: answer must contain 1 to %d safe UTF-8 bytes", maxAnswerBytes)
	}
	if len(citationPositions) < 1 || len(citationPositions) > maxAnswerCitations {
		return fmt.Errorf("sqlite: answer must contain 1 to %d citations", maxAnswerCitations)
	}
	sourceChanged := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		scope, err := pendingAskScope(ctx, tx, answerID)
		if err != nil {
			return err
		}
		valid, sourceCount, err := answerSourcesStillValid(ctx, tx, answerID, scope)
		if err != nil {
			return err
		}
		if !valid || sourceCount == 0 {
			if err := s.setAnswerTerminal(ctx, tx, answerID, MessageFailed,
				SourceChangedText, "SOURCE_CHANGED", "SOURCE_CHANGED"); err != nil {
				return err
			}
			sourceChanged = true
			return nil
		}
		for occurrence, position := range citationPositions {
			if position < 1 || position > sourceCount {
				return ErrInvalidCitation
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO answer_citations(answer_message_id, occurrence, source_position)
				VALUES (?, ?, ?)
			`, answerID, occurrence+1, position); err != nil {
				return fmt.Errorf("record answer citation: %w", err)
			}
		}
		return s.setAnswerTerminal(ctx, tx, answerID, MessageCompleted, content, "", "")
	})
	if err != nil {
		return err
	}
	if sourceChanged {
		return ErrAnswerSourceChanged
	}
	return nil
}

func (s *Store) RefuseAnswer(ctx context.Context, answerID, content, limitationCode string) error {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return err
	}
	if !validAnswerText(content) || !validRAGSafeCode(limitationCode) {
		return errors.New("sqlite: invalid controlled refusal")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := pendingAskScope(ctx, tx, answerID); err != nil {
			return err
		}
		return s.setAnswerTerminal(ctx, tx, answerID, MessageRefused, content, limitationCode, "")
	})
}

func (s *Store) FailAnswer(ctx context.Context, answerID, content, limitationCode, errorCode string) error {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return err
	}
	if !validAnswerText(content) || !validRAGSafeCode(limitationCode) || !validRAGSafeCode(errorCode) {
		return errors.New("sqlite: invalid controlled answer failure")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := pendingAskScope(ctx, tx, answerID); err != nil {
			return err
		}
		return s.setAnswerTerminal(ctx, tx, answerID, MessageFailed, content, limitationCode, errorCode)
	})
}

// ReconcileAllPendingAnswers is the startup-only recovery pass, called after
// acquiring the Vault lock and before ordinary writes are served. Every row
// belongs to the previous process and may have crossed the network boundary.
func (s *Store) ReconcileAllPendingAnswers(ctx context.Context) (int64, error) {
	if ctx == nil {
		return 0, errors.New("sqlite: nil context")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE conversation_messages
		SET status = 'failed', content = ?, limitation_code = 'OUTCOME_UNCERTAIN',
			error_code = 'OUTCOME_UNCERTAIN', completed_at = max(?, created_at)
		WHERE role = 'assistant' AND status = 'pending'
	`, OutcomeUncertainText, s.nowMicros())
	if err != nil {
		return 0, fmt.Errorf("sqlite: reconcile pending answers: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlite: count reconciled pending answers: %w", err)
	}
	return count, nil
}

// ReconcileExpiredPendingAnswers is the bounded same-process maintenance pass.
// It never touches a provider call whose persisted deadline is still in the
// future, and it never replays provider I/O.
func (s *Store) ReconcileExpiredPendingAnswers(ctx context.Context, limit int) (int64, error) {
	if ctx == nil {
		return 0, errors.New("sqlite: nil context")
	}
	if limit < 1 || limit > maxPendingReconcileBatch {
		return 0, fmt.Errorf("sqlite: pending answer reconciliation limit must be between 1 and %d", maxPendingReconcileBatch)
	}
	now := s.nowMicros()
	result, err := s.db.ExecContext(ctx, `
		UPDATE conversation_messages
		SET status = 'failed', content = ?, limitation_code = 'OUTCOME_UNCERTAIN',
			error_code = 'OUTCOME_UNCERTAIN', completed_at = max(?, created_at)
		WHERE id IN (
			SELECT id FROM conversation_messages
			WHERE role = 'assistant' AND status = 'pending' AND reconcile_after <= ?
			ORDER BY reconcile_after, created_at, id
			LIMIT ?
		)
		AND role = 'assistant' AND status = 'pending' AND reconcile_after <= ?
	`, OutcomeUncertainText, now, now, limit, now)
	if err != nil {
		return 0, fmt.Errorf("sqlite: reconcile expired pending answers: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlite: count reconciled expired answers: %w", err)
	}
	return count, nil
}

func (s *Store) setAnswerTerminal(ctx context.Context, tx *sql.Tx, answerID string, status MessageStatus, content, limitation, errorCode string) error {
	nowMicros := s.nowMicros()
	result, err := tx.ExecContext(ctx, `
		UPDATE conversation_messages
		SET status = ?, content = ?, limitation_code = NULLIF(?, ''),
			error_code = NULLIF(?, ''), completed_at = max(?, created_at)
		WHERE id = ? AND role = 'assistant' AND status = 'pending'
	`, string(status), content, limitation, errorCode, nowMicros, answerID)
	if err != nil {
		return fmt.Errorf("publish answer terminal state: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count published answer state: %w", err)
	}
	if count != 1 {
		return ErrAnswerNotPending
	}
	return nil
}

func validQuestion(value string) bool {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > maxAskQuestionBytes || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return false
		}
	}
	return true
}

func validAnswerText(value string) bool {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > maxAnswerBytes || strings.TrimSpace(value) == "" {
		return false
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return false
		}
	}
	return true
}

func validRAGSafeCode(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if (character < 'A' || character > 'Z') && (character < '0' || character > '9') && character != '_' {
			return false
		}
	}
	return true
}

func nullStringValue(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}
