package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type BeginAskParams struct {
	ConversationID    string
	ExpectedRevision  int64
	IdempotencyKey    string
	RequestHash       string
	UserMessageID     string
	AnswerMessageID   string
	Question          string
	ScopeCollectionID *string
	Retrieval         *AnswerRetrieval
}

// AskStart is the durable reservation made before retrieval or provider I/O.
type AskStart struct {
	Created          bool
	UserMessageID    string
	AnswerMessageID  string
	ProviderConfig   OllamaConfig
	AcceptedRevision int64
}

// BeginAsk atomically checks idempotency and the conversation revision, binds
// the active provider version, writes the completed user message and pending
// assistant message, and advances the conversation revision.
func (s *Store) BeginAsk(ctx context.Context, params BeginAskParams) (AskStart, error) {
	if err := validateBeginAsk(params); err != nil {
		return AskStart{}, err
	}
	var result AskStart
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var appliedHash, userID, answerID string
		var configVersion, acceptedExpectedRevision int64
		err := tx.QueryRowContext(ctx, `
			SELECT a.request_hash, a.user_message_id, a.answer_message_id,
				m.provider_config_version, a.expected_revision
			FROM ask_requests AS a
			JOIN conversation_messages AS m ON m.id = a.answer_message_id
			WHERE a.conversation_id = ? AND a.idempotency_key = ?
		`, params.ConversationID, params.IdempotencyKey).Scan(
			&appliedHash, &userID, &answerID, &configVersion, &acceptedExpectedRevision,
		)
		switch {
		case err == nil:
			if appliedHash != params.RequestHash {
				return ErrAskIdempotency
			}
			config, err := scanOllamaConfig(tx.QueryRowContext(ctx,
				ollamaConfigSelect+" WHERE config_version = ?", configVersion))
			if err != nil {
				return fmt.Errorf("read replayed Ollama configuration: %w", err)
			}
			result = AskStart{
				Created: false, UserMessageID: userID, AnswerMessageID: answerID,
				ProviderConfig: config, AcceptedRevision: acceptedExpectedRevision + 1,
			}
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("inspect Ask idempotency key: %w", err)
		}

		var currentRevision, maxOrdinal, maxMessageCreatedAt int64
		if err := tx.QueryRowContext(ctx, `
			SELECT revision FROM conversations WHERE id = ?
		`, params.ConversationID).Scan(&currentRevision); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("read conversation revision: %w", err)
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `
			SELECT count(*) FROM conversation_messages
			WHERE conversation_id = ? AND role = 'assistant' AND status = 'pending'
		`, params.ConversationID).Scan(&pending); err != nil {
			return fmt.Errorf("inspect pending answer before Ask: %w", err)
		}
		if pending != 0 {
			return ErrConversationBusy
		}
		if currentRevision != params.ExpectedRevision {
			return ErrConversationRevision
		}
		config, err := scanOllamaConfig(tx.QueryRowContext(ctx, ollamaConfigSelect+" WHERE is_active = 1"))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOllamaNotConfigured
		}
		if err != nil {
			return fmt.Errorf("read selected Ollama configuration: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(max(ordinal), 0), COALESCE(max(created_at), -1)
			FROM conversation_messages
			WHERE conversation_id = ?
		`, params.ConversationID).Scan(&maxOrdinal, &maxMessageCreatedAt); err != nil {
			return fmt.Errorf("read conversation message ordinal: %w", err)
		}
		userCreatedAt := s.nowMicros()
		if userCreatedAt <= maxMessageCreatedAt {
			if maxMessageCreatedAt == int64(^uint64(0)>>1) {
				return errors.New("conversation message timestamp exhausted")
			}
			userCreatedAt = maxMessageCreatedAt + 1
		}
		if userCreatedAt == int64(^uint64(0)>>1) {
			return errors.New("conversation message timestamp exhausted")
		}
		answerCreatedAt := userCreatedAt + 1
		reconcileAfter, err := addAnswerReconcileDeadline(answerCreatedAt, config.Timeout)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conversation_messages(
				id, conversation_id, ordinal, role, status, content,
				provider_config_version, limitation_code, error_code,
				created_at, completed_at, reconcile_after
			) VALUES (?, ?, ?, 'user', 'completed', ?, NULL, NULL, NULL, ?, ?, NULL)
		`, params.UserMessageID, params.ConversationID, maxOrdinal+1, params.Question,
			userCreatedAt, userCreatedAt); err != nil {
			return fmt.Errorf("insert user message: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conversation_messages(
				id, conversation_id, ordinal, role, status, content,
				provider_config_version, limitation_code, error_code,
				created_at, completed_at, reconcile_after
			) VALUES (?, ?, ?, 'assistant', 'pending', '', ?, NULL, NULL, ?, NULL, ?)
		`, params.AnswerMessageID, params.ConversationID, maxOrdinal+2,
			config.Version, answerCreatedAt, reconcileAfter); err != nil {
			return fmt.Errorf("insert pending answer: %w", err)
		}
		var scope any
		if params.ScopeCollectionID != nil {
			scope = *params.ScopeCollectionID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO ask_requests(
				conversation_id, idempotency_key, request_hash, expected_revision,
				user_message_id, answer_message_id, scope_collection_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, params.ConversationID, params.IdempotencyKey, params.RequestHash,
			params.ExpectedRevision, params.UserMessageID, params.AnswerMessageID,
			scope, userCreatedAt); err != nil {
			return fmt.Errorf("insert Ask request: %w", err)
		}
		if err := insertAnswerRetrieval(ctx, tx, params.AnswerMessageID, params.Retrieval); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `
			UPDATE conversations SET revision = revision + 1, updated_at = max(?, updated_at)
			WHERE id = ? AND revision = ?
		`, answerCreatedAt, params.ConversationID, params.ExpectedRevision)
		if err != nil {
			return fmt.Errorf("advance conversation revision: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil || count != 1 {
			return ErrConversationRevision
		}
		result = AskStart{
			Created: true, UserMessageID: params.UserMessageID,
			AnswerMessageID: params.AnswerMessageID, ProviderConfig: config,
			AcceptedRevision: params.ExpectedRevision + 1,
		}
		return nil
	})
	if err != nil {
		return AskStart{}, err
	}
	return result, nil
}

// ArmAnswerInvocation moves the persisted recovery deadline to the actual
// provider-call boundary. It races safely with runtime reconciliation: either
// this transaction extends a still-pending row, or reconciliation wins and no
// provider call is allowed to start.
func (s *Store) ArmAnswerInvocation(ctx context.Context, answerID string) (time.Time, error) {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return time.Time{}, err
	}
	var deadline int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var status string
		var timeoutMillis, createdAt, currentDeadline int64
		err := tx.QueryRowContext(ctx, `
			SELECT m.status, c.timeout_milliseconds, m.created_at, m.reconcile_after
			FROM conversation_messages AS m
			JOIN ollama_config_versions AS c
				ON c.config_version = m.provider_config_version
			WHERE m.id = ? AND m.role = 'assistant'
		`, answerID).Scan(&status, &timeoutMillis, &createdAt, &currentDeadline)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read answer invocation deadline: %w", err)
		}
		if MessageStatus(status) != MessagePending {
			return ErrAnswerNotPending
		}
		base := max(s.nowMicros(), createdAt)
		deadline, err = addAnswerReconcileDeadline(base, time.Duration(timeoutMillis)*time.Millisecond)
		if err != nil {
			return err
		}
		deadline = max(deadline, currentDeadline)
		result, err := tx.ExecContext(ctx, `
			UPDATE conversation_messages SET reconcile_after = ?
			WHERE id = ? AND role = 'assistant' AND status = 'pending'
		`, deadline, answerID)
		if err != nil {
			return fmt.Errorf("arm answer invocation deadline: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count armed answer invocation: %w", err)
		}
		if count != 1 {
			return ErrAnswerNotPending
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMicro(deadline).UTC(), nil
}

func addAnswerReconcileDeadline(createdAt int64, providerTimeout time.Duration) (int64, error) {
	delta := providerTimeout.Microseconds() + answerReconcileGrace.Microseconds()
	const maxInt64 = int64(^uint64(0) >> 1)
	if createdAt < 0 || delta <= 0 || createdAt > maxInt64-delta {
		return 0, errors.New("sqlite: answer reconciliation deadline overflow")
	}
	return createdAt + delta, nil
}

func validateBeginAsk(params BeginAskParams) error {
	for field, value := range map[string]string{
		"conversation id":   params.ConversationID,
		"user message id":   params.UserMessageID,
		"answer message id": params.AnswerMessageID,
	} {
		if err := validateIdentifier(field, value); err != nil {
			return err
		}
	}
	if params.UserMessageID == params.AnswerMessageID {
		return errors.New("sqlite: user and answer message identifiers must differ")
	}
	if params.ExpectedRevision < 0 {
		return errors.New("sqlite: expected conversation revision must not be negative")
	}
	if !validOpaqueText(params.IdempotencyKey, maxIdempotencyKeyBytes) {
		return fmt.Errorf("sqlite: Ask idempotency key must contain 1 to %d safe UTF-8 bytes", maxIdempotencyKeyBytes)
	}
	if !validLowerHex(params.RequestHash, sha256.Size*2) {
		return errors.New("sqlite: Ask request hash must be lowercase SHA-256")
	}
	if !validQuestion(params.Question) {
		return fmt.Errorf("sqlite: Ask question must contain 1 to %d safe UTF-8 bytes", maxAskQuestionBytes)
	}
	if params.ScopeCollectionID != nil {
		if err := validateIdentifier("scope collection id", *params.ScopeCollectionID); err != nil {
			return err
		}
	}
	if params.Retrieval != nil && params.ScopeCollectionID == nil {
		return errors.New("sqlite: planned answers require a collection scope")
	}
	return validateAnswerRetrieval(params.Retrieval)
}
