package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

func (s *Store) GetAnswer(ctx context.Context, answerID string) (Answer, error) {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return Answer{}, err
	}
	if ctx == nil {
		return Answer{}, errors.New("sqlite: nil context")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Answer{}, fmt.Errorf("sqlite: begin answer read: %w", err)
	}
	defer tx.Rollback()
	answer, err := readAnswer(ctx, tx, answerID)
	if err != nil {
		return Answer{}, err
	}
	if err := tx.Commit(); err != nil {
		return Answer{}, fmt.Errorf("sqlite: finish answer read: %w", err)
	}
	return answer, nil
}

func readAnswer(ctx context.Context, tx *sql.Tx, answerID string) (Answer, error) {
	var answer Answer
	var status string
	var scope, limitation, errorCode sql.NullString
	var createdAt int64
	var completedAt sql.NullInt64
	var reconcileAfter int64
	err := tx.QueryRowContext(ctx, `
		SELECT assistant.id, assistant.conversation_id, c.revision, user.content,
			assistant.status, assistant.content, assistant.provider_config_version,
			a.scope_collection_id, assistant.limitation_code, assistant.error_code,
			assistant.created_at, assistant.completed_at, assistant.reconcile_after
		FROM conversation_messages AS assistant
		JOIN ask_requests AS a ON a.answer_message_id = assistant.id
		JOIN conversation_messages AS user ON user.id = a.user_message_id
		JOIN conversations AS c ON c.id = assistant.conversation_id
		WHERE assistant.id = ? AND assistant.role = 'assistant'
	`, answerID).Scan(
		&answer.ID, &answer.ConversationID, &answer.ConversationRevision,
		&answer.Question, &status, &answer.Content, &answer.ProviderConfigVersion,
		&scope, &limitation, &errorCode, &createdAt, &completedAt, &reconcileAfter,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Answer{}, ErrNotFound
	}
	if err != nil {
		return Answer{}, fmt.Errorf("sqlite: read answer: %w", err)
	}
	answer.Status = MessageStatus(status)
	answer.LimitationCode = limitation.String
	answer.ErrorCode = errorCode.String
	answer.CreatedAt = time.UnixMicro(createdAt).UTC()
	answer.ReconcileAfter = time.UnixMicro(reconcileAfter).UTC()
	if scope.Valid {
		value := scope.String
		answer.ScopeCollectionID = &value
	}
	if completedAt.Valid {
		value := time.UnixMicro(completedAt.Int64).UTC()
		answer.CompletedAt = &value
	}

	answer.Retrieval, err = readAnswerRetrieval(ctx, tx, answerID)
	if err != nil {
		return Answer{}, err
	}
	answer.Sources, answer.Citations, err = readAnswerEvidence(ctx, tx, answerID)
	if err != nil {
		return Answer{}, err
	}
	return answer, nil
}

func readAnswerEvidence(ctx context.Context, tx *sql.Tx, answerID string) ([]AnswerSource, []Citation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT s.source_position, s.chunk_id, s.document_id, s.revision_id,
			s.chunk_ordinal, s.content_hash, s.document_title, c.content
		FROM answer_sources AS s
		JOIN chunks AS c ON c.id = s.chunk_id
		WHERE s.answer_message_id = ? ORDER BY s.source_position
	`, answerID)
	if err != nil {
		return nil, nil, fmt.Errorf("sqlite: read answer sources: %w", err)
	}
	sources := make([]AnswerSource, 0)
	for rows.Next() {
		var source AnswerSource
		if err := rows.Scan(&source.Position, &source.ChunkID, &source.DocumentID,
			&source.RevisionID, &source.ChunkOrdinal, &source.ContentHash,
			&source.DocumentTitle, &source.Content); err != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("sqlite: scan answer source: %w", err)
		}
		digest := sha256.Sum256([]byte(source.Content))
		if hex.EncodeToString(digest[:]) != source.ContentHash {
			_ = rows.Close()
			return nil, nil, ErrAnswerSourceChanged
		}
		sources = append(sources, source)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("sqlite: close answer sources: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("sqlite: iterate answer sources: %w", err)
	}

	rows, err = tx.QueryContext(ctx, `
		SELECT occurrence, source_position FROM answer_citations
		WHERE answer_message_id = ? ORDER BY occurrence
	`, answerID)
	if err != nil {
		return nil, nil, fmt.Errorf("sqlite: read answer citations: %w", err)
	}
	citations := make([]Citation, 0)
	for rows.Next() {
		var citation Citation
		if err := rows.Scan(&citation.Occurrence, &citation.Position); err != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("sqlite: scan answer citation: %w", err)
		}
		citations = append(citations, citation)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("sqlite: close answer citations: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("sqlite: iterate answer citations: %w", err)
	}
	return sources, citations, nil
}
