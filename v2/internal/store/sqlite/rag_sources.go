package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// BindAnswerSources revalidates the results returned by the shared Search
// function and freezes the exact ordered source set before provider I/O.
func (s *Store) BindAnswerSources(ctx context.Context, answerID string, hits []ChunkHit) ([]AnswerSource, error) {
	if err := validateIdentifier("answer message id", answerID); err != nil {
		return nil, err
	}
	if err := validateAnswerHits(hits); err != nil {
		return nil, err
	}
	bound := make([]AnswerSource, 0, len(hits))
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		scope, err := pendingAskScope(ctx, tx, answerID)
		if err != nil {
			return err
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `
			SELECT count(*) FROM answer_sources WHERE answer_message_id = ?
		`, answerID).Scan(&existing); err != nil {
			return fmt.Errorf("inspect existing answer sources: %w", err)
		}
		if existing != 0 {
			return ErrAnswerNotPending
		}
		for index, hit := range hits {
			var actual ChunkHit
			var title string
			err := tx.QueryRowContext(ctx, `
				SELECT c.id, c.document_id, c.revision_id, c.ordinal, c.content, d.title
				FROM chunks AS c
				JOIN documents AS d ON d.id = c.document_id
				JOIN document_revisions AS r
					ON r.document_id = c.document_id AND r.id = c.revision_id
				WHERE c.id = ? AND d.status = 'active' AND r.is_active = 1
					AND (? IS NULL OR EXISTS (
						SELECT 1 FROM collection_documents AS cd
						WHERE cd.collection_id = ? AND cd.document_id = c.document_id
					))
			`, hit.ChunkID, nullStringValue(scope), nullStringValue(scope)).Scan(
				&actual.ChunkID, &actual.DocumentID, &actual.RevisionID,
				&actual.Ordinal, &actual.Content, &title,
			)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrAnswerSourceChanged
			}
			if err != nil {
				return fmt.Errorf("revalidate answer source: %w", err)
			}
			if actual.ChunkID != hit.ChunkID || actual.DocumentID != hit.DocumentID ||
				actual.RevisionID != hit.RevisionID || actual.Ordinal != hit.Ordinal ||
				actual.Content != hit.Content || !validDisplayText(title, maxDocumentTitleBytes) {
				return ErrAnswerSourceChanged
			}
			digest := sha256.Sum256([]byte(actual.Content))
			source := AnswerSource{
				Position: index + 1, ChunkID: actual.ChunkID,
				DocumentID: actual.DocumentID, RevisionID: actual.RevisionID,
				ChunkOrdinal: actual.Ordinal, ContentHash: hex.EncodeToString(digest[:]),
				DocumentTitle: title,
				Content:       actual.Content,
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO answer_sources(
					answer_message_id, source_position, chunk_id, document_id,
					revision_id, chunk_ordinal, content_hash, document_title
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			`, answerID, source.Position, source.ChunkID, source.DocumentID,
				source.RevisionID, source.ChunkOrdinal, source.ContentHash,
				source.DocumentTitle); err != nil {
				return fmt.Errorf("freeze answer source: %w", err)
			}
			bound = append(bound, source)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return bound, nil
}

func pendingAskScope(ctx context.Context, tx *sql.Tx, answerID string) (sql.NullString, error) {
	var status string
	var scope sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT m.status, a.scope_collection_id
		FROM conversation_messages AS m
		JOIN ask_requests AS a ON a.answer_message_id = m.id
		WHERE m.id = ? AND m.role = 'assistant'
	`, answerID).Scan(&status, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullString{}, ErrNotFound
	}
	if err != nil {
		return sql.NullString{}, fmt.Errorf("read pending answer: %w", err)
	}
	if MessageStatus(status) != MessagePending {
		return sql.NullString{}, ErrAnswerNotPending
	}
	return scope, nil
}

func answerSourcesStillValid(ctx context.Context, tx *sql.Tx, answerID string, scope sql.NullString) (bool, int, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT s.source_position, s.chunk_id, s.document_id, s.revision_id,
			s.chunk_ordinal, s.content_hash, s.document_title,
			c.id, c.document_id, c.revision_id, c.ordinal, c.content, d.title,
			d.status, r.is_active,
			CASE WHEN ? IS NULL THEN 1 ELSE EXISTS (
				SELECT 1 FROM collection_documents AS cd
				WHERE cd.collection_id = ? AND cd.document_id = c.document_id
			) END
		FROM answer_sources AS s
		LEFT JOIN chunks AS c ON c.id = s.chunk_id
		LEFT JOIN documents AS d ON d.id = c.document_id
		LEFT JOIN document_revisions AS r
			ON r.document_id = c.document_id AND r.id = c.revision_id
		WHERE s.answer_message_id = ?
		ORDER BY s.source_position
	`, nullStringValue(scope), nullStringValue(scope), answerID)
	if err != nil {
		return false, 0, fmt.Errorf("read frozen answer sources: %w", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var source AnswerSource
		var chunkID, documentID, revisionID, content, title, status sql.NullString
		var ordinal, active, inScope sql.NullInt64
		if err := rows.Scan(&source.Position, &source.ChunkID, &source.DocumentID,
			&source.RevisionID, &source.ChunkOrdinal, &source.ContentHash,
			&source.DocumentTitle, &chunkID, &documentID, &revisionID,
			&ordinal, &content, &title, &status, &active, &inScope); err != nil {
			return false, 0, fmt.Errorf("scan frozen answer source: %w", err)
		}
		count++
		if source.Position != count || !chunkID.Valid || chunkID.String != source.ChunkID ||
			!documentID.Valid || documentID.String != source.DocumentID ||
			!revisionID.Valid || revisionID.String != source.RevisionID ||
			!ordinal.Valid || int(ordinal.Int64) != source.ChunkOrdinal ||
			!content.Valid || !title.Valid || title.String != source.DocumentTitle ||
			!status.Valid || status.String != "active" || !active.Valid || active.Int64 != 1 ||
			!inScope.Valid || inScope.Int64 != 1 {
			return false, count, nil
		}
		digest := sha256.Sum256([]byte(content.String))
		if hex.EncodeToString(digest[:]) != source.ContentHash {
			return false, count, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, count, fmt.Errorf("iterate frozen answer sources: %w", err)
	}
	return true, count, nil
}

func validateAnswerHits(hits []ChunkHit) error {
	if len(hits) < 1 || len(hits) > maxAnswerSources {
		return fmt.Errorf("sqlite: answer source count must be between 1 and %d", maxAnswerSources)
	}
	seen := make(map[string]struct{}, len(hits))
	total := 0
	for _, hit := range hits {
		for field, value := range map[string]string{
			"chunk id": hit.ChunkID, "document id": hit.DocumentID, "revision id": hit.RevisionID,
		} {
			if err := validateIdentifier(field, value); err != nil {
				return err
			}
		}
		if _, exists := seen[hit.ChunkID]; exists {
			return errors.New("sqlite: duplicate answer source chunk")
		}
		seen[hit.ChunkID] = struct{}{}
		if hit.Ordinal < 0 || !utf8.ValidString(hit.Content) || strings.TrimSpace(hit.Content) == "" {
			return errors.New("sqlite: invalid answer source content")
		}
		total += len(hit.Content)
		if total > maxAnswerSourceBytes {
			return fmt.Errorf("sqlite: answer source content exceeds %d bytes", maxAnswerSourceBytes)
		}
	}
	return nil
}
