package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CollectionMember is one persisted M:N edge plus its current document view.
type CollectionMember struct {
	Document Document
	AddedAt  time.Time
}

// CollectionMemberCursor is the exact newest-first membership keyset.
type CollectionMemberCursor struct {
	AddedAt    time.Time
	DocumentID string
}

// CollectionMemberPage includes the collection revision that membership
// mutations must compare and the next stable membership cursor.
type CollectionMemberPage struct {
	Collection Collection
	Members    []CollectionMember
	Next       *CollectionMemberCursor
}

// AddDocumentToCollection idempotently records one side of the real M:N
// membership relation.
func (s *Store) AddDocumentToCollection(ctx context.Context, collectionID, documentID string) error {
	_, _, err := s.mutateCollectionMember(ctx, collectionID, documentID, nil, true)
	return err
}

// AddDocumentToCollectionExpected applies a desired-present M:N edge. An
// already-present active member is an idempotent replay; a real insert requires
// the exact collection revision.
func (s *Store) AddDocumentToCollectionExpected(ctx context.Context, collectionID, documentID string, expectedRevision int64) (Collection, bool, error) {
	return s.mutateCollectionMember(ctx, collectionID, documentID, &expectedRevision, true)
}

// RemoveDocumentFromCollectionExpected applies a desired-absent M:N edge. An
// absent edge is idempotent. If an old remove races with a later re-add, the
// edge is present and its stale expected revision conflicts instead of deleting
// the new membership.
func (s *Store) RemoveDocumentFromCollectionExpected(ctx context.Context, collectionID, documentID string, expectedRevision int64) (Collection, bool, error) {
	return s.mutateCollectionMember(ctx, collectionID, documentID, &expectedRevision, false)
}

// ListCollectionMembersPage returns a consistent collection projection and
// (added_at DESC,document_id ASC) membership keyset page.
func (s *Store) ListCollectionMembersPage(ctx context.Context, collectionID string, limit int, after *CollectionMemberCursor) (CollectionMemberPage, error) {
	if err := validateIdentifier("collection id", collectionID); err != nil {
		return CollectionMemberPage{}, err
	}
	if err := validateCatalogLimit("collection member", limit); err != nil {
		return CollectionMemberPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CollectionMemberPage{}, fmt.Errorf("sqlite: begin collection member read: %w", err)
	}
	defer tx.Rollback()
	collection, err := scanCollection(tx.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", collectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return CollectionMemberPage{}, ErrNotFound
	}
	if err != nil {
		return CollectionMemberPage{}, fmt.Errorf("sqlite: read member collection: %w", err)
	}
	query := `
		SELECT ` + documentProjectionColumns + `, cd.added_at
		FROM collection_documents AS cd
		JOIN documents AS d ON d.id = cd.document_id
		` + documentProjectionJoins + `
		WHERE cd.collection_id = ?`
	args := []any{collectionID}
	if after != nil {
		stamp, err := validateCatalogCursor("collection member", after.AddedAt, after.DocumentID)
		if err != nil {
			return CollectionMemberPage{}, err
		}
		query += " AND (cd.added_at < ? OR (cd.added_at = ? AND cd.document_id > ?))"
		args = append(args, stamp, stamp, after.DocumentID)
	}
	query += " ORDER BY cd.added_at DESC, cd.document_id ASC LIMIT ?"
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return CollectionMemberPage{}, fmt.Errorf("sqlite: list collection members: %w", err)
	}
	members := make([]CollectionMember, 0, limit+1)
	for rows.Next() {
		member, err := scanCollectionMember(rows)
		if err != nil {
			rows.Close()
			return CollectionMemberPage{}, fmt.Errorf("sqlite: scan collection member: %w", err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CollectionMemberPage{}, fmt.Errorf("sqlite: iterate collection members: %w", err)
	}
	if err := rows.Close(); err != nil {
		return CollectionMemberPage{}, fmt.Errorf("sqlite: close collection members: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return CollectionMemberPage{}, fmt.Errorf("sqlite: finish collection member read: %w", err)
	}
	page := CollectionMemberPage{Collection: collection, Members: members}
	if len(page.Members) > limit {
		page.Members = page.Members[:limit]
		last := page.Members[len(page.Members)-1]
		page.Next = &CollectionMemberCursor{AddedAt: last.AddedAt, DocumentID: last.Document.ID}
	}
	return page, nil
}

func (s *Store) mutateCollectionMember(ctx context.Context, collectionID, documentID string, expectedRevision *int64, add bool) (Collection, bool, error) {
	if err := validateIdentifier("collection id", collectionID); err != nil {
		return Collection{}, false, err
	}
	if err := validateIdentifier("document id", documentID); err != nil {
		return Collection{}, false, err
	}
	if expectedRevision != nil && *expectedRevision < 0 {
		return Collection{}, false, errors.New("sqlite: expected collection revision must not be negative")
	}
	var collection Collection
	changed := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		current, err := scanCollection(tx.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", collectionID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("sqlite: read collection for membership: %w", err)
		}
		if add {
			var documentStatus string
			err := tx.QueryRowContext(ctx, "SELECT status FROM documents WHERE id = ?", documentID).Scan(&documentStatus)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("sqlite: read member document: %w", err)
			}
			if documentStatus != "active" {
				return fmt.Errorf("%w: only active documents may be added to collections", ErrLifecycleConflict)
			}
		}
		var present int
		err = tx.QueryRowContext(ctx, `
			SELECT 1 FROM collection_documents
			WHERE collection_id = ? AND document_id = ?
		`, collectionID, documentID).Scan(&present)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("sqlite: inspect collection membership: %w", err)
		}
		isPresent := err == nil
		if isPresent == add {
			collection = current
			return nil
		}
		if expectedRevision != nil && current.Revision != *expectedRevision {
			return ErrRevisionConflict
		}
		if add {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO collection_documents(collection_id, document_id, added_at)
				VALUES (?, ?, ?)
			`, collectionID, documentID, s.nowMicros()); err != nil {
				return fmt.Errorf("sqlite: add document to collection: %w", err)
			}
		} else if _, err := tx.ExecContext(ctx, `
			DELETE FROM collection_documents WHERE collection_id = ? AND document_id = ?
		`, collectionID, documentID); err != nil {
			return fmt.Errorf("sqlite: remove document from collection: %w", err)
		}
		now := s.nowMicros()
		updated, err := tx.ExecContext(ctx, `
			UPDATE collections SET updated_at = max(updated_at + 1, ?)
			WHERE id = ? AND updated_at = ?
		`, now, collectionID, current.Revision)
		if err != nil {
			return fmt.Errorf("sqlite: advance collection revision: %w", err)
		}
		if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
			return ErrRevisionConflict
		}
		collection, err = scanCollection(tx.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", collectionID))
		if err != nil {
			return fmt.Errorf("sqlite: read updated collection: %w", err)
		}
		changed = true
		return nil
	})
	if err != nil {
		return Collection{}, false, err
	}
	return collection, changed, nil
}

func scanCollectionMember(row scanner) (CollectionMember, error) {
	var member CollectionMember
	var revision sql.NullString
	var createdAt, updatedAt, addedAt int64
	if err := row.Scan(
		&member.Document.ID, &member.Document.Title, &member.Document.MediaType,
		&member.Document.Status, &revision, &member.Document.IngestionJobID,
		&member.Document.IngestionStatus, &member.Document.IngestionErrorCode,
		&member.Document.IngestionAttempt, &member.Document.IngestionMaxAttempts,
		&createdAt, &updatedAt, &addedAt,
	); err != nil {
		return CollectionMember{}, err
	}
	member.Document.ActiveRevisionID = revision.String
	member.Document.CreatedAt = time.UnixMicro(createdAt).UTC()
	member.Document.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	member.Document.Revision = updatedAt
	member.AddedAt = time.UnixMicro(addedAt).UTC()
	return member, nil
}
