package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"unicode/utf8"
)

// AnswerRetrieval is the immutable plan provenance accepted with an answer.
// Scope lives in ask_requests and the original question in the user message;
// neither is inferred again from current UI or model configuration.
type AnswerRetrieval struct {
	PlanID               string
	SearchQuery          string
	PlannerProvider      string
	PlannerModel         string
	PlannerConfigVersion int64
	PlannerPromptSHA256  string
}

// LookupAskReplay checks durable identity before a caller resolves an ephemeral
// plan. BeginAsk repeats this check in its write transaction to arbitrate races.
func (s *Store) LookupAskReplay(ctx context.Context, conversationID, key, requestHash string) (Answer, bool, error) {
	if ctx == nil {
		return Answer{}, false, errors.New("sqlite: nil context")
	}
	if err := validateIdentifier("conversation id", conversationID); err != nil {
		return Answer{}, false, err
	}
	if !validOpaqueText(key, maxIdempotencyKeyBytes) || !validLowerHex(requestHash, sha256.Size*2) {
		return Answer{}, false, errors.New("sqlite: invalid Ask replay identity")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Answer{}, false, fmt.Errorf("sqlite: begin Ask replay read: %w", err)
	}
	defer tx.Rollback()
	var appliedHash, answerID string
	err = tx.QueryRowContext(ctx, `
		SELECT request_hash, answer_message_id FROM ask_requests
		WHERE conversation_id = ? AND idempotency_key = ?
	`, conversationID, key).Scan(&appliedHash, &answerID)
	if errors.Is(err, sql.ErrNoRows) {
		return Answer{}, false, nil
	}
	if err != nil {
		return Answer{}, false, fmt.Errorf("sqlite: read Ask replay identity: %w", err)
	}
	if appliedHash != requestHash {
		return Answer{}, false, ErrAskIdempotency
	}
	answer, err := readAnswer(ctx, tx, answerID)
	if err != nil {
		return Answer{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Answer{}, false, fmt.Errorf("sqlite: finish Ask replay read: %w", err)
	}
	return answer, true, nil
}

func validateAnswerRetrieval(value *AnswerRetrieval) error {
	if value == nil {
		return nil
	}
	if !validLowerHex(value.PlanID, 32) || !validQuestion(value.SearchQuery) || utf8.RuneCountInString(value.SearchQuery) < 3 ||
		(value.PlannerProvider != "ollama" && value.PlannerProvider != "openai-compatible") ||
		!validOpaqueText(value.PlannerModel, maxOllamaModelBytes) || value.PlannerConfigVersion < 1 ||
		!validLowerHex(value.PlannerPromptSHA256, sha256.Size*2) {
		return errors.New("sqlite: invalid accepted answer retrieval provenance")
	}
	return nil
}

func insertAnswerRetrieval(ctx context.Context, tx *sql.Tx, answerID string, value *AnswerRetrieval) error {
	if value == nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO answer_retrievals(answer_message_id, plan_id, search_query,
			planner_provider, planner_model, planner_config_version, planner_prompt_sha256)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, answerID, value.PlanID, value.SearchQuery, value.PlannerProvider, value.PlannerModel,
		value.PlannerConfigVersion, value.PlannerPromptSHA256)
	if err != nil {
		return fmt.Errorf("insert accepted answer retrieval provenance: %w", err)
	}
	return nil
}

func readAnswerRetrieval(ctx context.Context, tx *sql.Tx, answerID string) (*AnswerRetrieval, error) {
	var value AnswerRetrieval
	err := tx.QueryRowContext(ctx, `
		SELECT plan_id, search_query, planner_provider, planner_model,
			planner_config_version, planner_prompt_sha256
		FROM answer_retrievals WHERE answer_message_id = ?
	`, answerID).Scan(&value.PlanID, &value.SearchQuery, &value.PlannerProvider,
		&value.PlannerModel, &value.PlannerConfigVersion, &value.PlannerPromptSHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: read answer retrieval provenance: %w", err)
	}
	return &value, nil
}
