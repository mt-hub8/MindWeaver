package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Collection is the minimal collection projection.
type Collection struct {
	ID          string
	Name        string
	MemberCount int
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Revision    int64
}

// CollectionCursor is the exact keyset position for newest-first collection reads.
type CollectionCursor struct {
	CreatedAt time.Time
	ID        string
}

// CollectionPage is one bounded stable collection page.
type CollectionPage struct {
	Collections []Collection
	Next        *CollectionCursor
}

// CreateCollection creates one bounded collection.
func (s *Store) CreateCollection(ctx context.Context, id, name string) (Collection, error) {
	collection, created, err := s.CreateCollectionIdempotent(ctx, id, name)
	if err != nil {
		return Collection{}, err
	}
	if !created {
		return Collection{}, errors.New("sqlite: collection id already exists")
	}
	return collection, nil
}

// CreateCollectionIdempotent binds the caller's durable command identity to
// exactly one normalized creation name. A replay returns the current
// projection even if the collection was later renamed; reusing that identity
// for a different creation request conflicts.
func (s *Store) CreateCollectionIdempotent(ctx context.Context, id, name string) (Collection, bool, error) {
	if err := validateIdentifier("collection id", id); err != nil {
		return Collection{}, false, err
	}
	name = strings.TrimSpace(name)
	if !validDisplayText(name, 1024) {
		return Collection{}, false, errors.New("sqlite: collection name must contain 1 to 1024 safe UTF-8 bytes")
	}
	var collection Collection
	created := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := scanCollection(tx.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", id))
		switch {
		case err == nil:
			var creationName string
			if err := tx.QueryRowContext(ctx, `
				SELECT coalesce(creation_name, name) FROM collections WHERE id = ?
			`, id).Scan(&creationName); err != nil {
				return fmt.Errorf("sqlite: read collection creation identity: %w", err)
			}
			if creationName != name {
				return ErrIdempotencyConflict
			}
			collection = existing
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("sqlite: inspect collection command identity: %w", err)
		}
		var conflictingID string
		err = tx.QueryRowContext(ctx, "SELECT id FROM collections WHERE name = ? COLLATE NOCASE", name).Scan(&conflictingID)
		switch {
		case err == nil:
			return ErrCollectionNameConflict
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("sqlite: inspect collection name: %w", err)
		}
		now := s.nowMicros()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO collections(id, name, created_at, updated_at, creation_name)
			VALUES (?, ?, ?, ?, ?)
		`, id, name, now, now, name); err != nil {
			return fmt.Errorf("sqlite: create collection: %w", err)
		}
		collection = Collection{
			ID: id, Name: name, MemberCount: 0, CreatedAt: time.UnixMicro(now).UTC(),
			UpdatedAt: time.UnixMicro(now).UTC(), Revision: now,
		}
		created = true
		return nil
	})
	if err != nil {
		return Collection{}, false, err
	}
	return collection, created, nil
}

// GetCollection reads one collection and its optimistic revision.
func (s *Store) GetCollection(ctx context.Context, id string) (Collection, error) {
	if err := validateIdentifier("collection id", id); err != nil {
		return Collection{}, err
	}
	collection, err := scanCollection(s.db.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, ErrNotFound
	}
	if err != nil {
		return Collection{}, fmt.Errorf("sqlite: get collection: %w", err)
	}
	return collection, nil
}

// ListCollectionsPage returns (created_at DESC,id ASC) keyset pages.
func (s *Store) ListCollectionsPage(ctx context.Context, limit int, after *CollectionCursor) (CollectionPage, error) {
	if err := validateCatalogLimit("collection", limit); err != nil {
		return CollectionPage{}, err
	}
	query := collectionSelect
	args := make([]any, 0, 3)
	if after != nil {
		stamp, err := validateCatalogCursor("collection", after.CreatedAt, after.ID)
		if err != nil {
			return CollectionPage{}, err
		}
		query += " WHERE (c.created_at < ? OR (c.created_at = ? AND c.id > ?))"
		args = append(args, stamp, stamp, after.ID)
	}
	query += " ORDER BY c.created_at DESC, c.id ASC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return CollectionPage{}, fmt.Errorf("sqlite: list collections: %w", err)
	}
	defer rows.Close()
	items := make([]Collection, 0, limit+1)
	for rows.Next() {
		item, err := scanCollection(rows)
		if err != nil {
			return CollectionPage{}, fmt.Errorf("sqlite: scan collection: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return CollectionPage{}, fmt.Errorf("sqlite: iterate collections: %w", err)
	}
	page := CollectionPage{Collections: items}
	if len(page.Collections) > limit {
		page.Collections = page.Collections[:limit]
		last := page.Collections[len(page.Collections)-1]
		page.Next = &CollectionCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return page, nil
}

// RenameCollectionExpected changes the user-visible name at the exact observed
// collection revision. Repeating a rename after it has already reached the
// requested name is an idempotent desired-state replay.
func (s *Store) RenameCollectionExpected(ctx context.Context, collectionID, name string, expectedRevision int64) (Collection, bool, error) {
	if err := validateIdentifier("collection id", collectionID); err != nil {
		return Collection{}, false, err
	}
	name = strings.TrimSpace(name)
	if !validDisplayText(name, maxDocumentTitleBytes) {
		return Collection{}, false, errors.New("sqlite: collection name must contain 1 to 1024 safe UTF-8 bytes")
	}
	if expectedRevision < 0 {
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
			return fmt.Errorf("sqlite: read collection for rename: %w", err)
		}
		if current.Name == name {
			collection = current
			return nil
		}
		if current.Revision != expectedRevision {
			return ErrRevisionConflict
		}
		var conflictingID string
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM collections
			WHERE name = ? COLLATE NOCASE AND id <> ?
		`, name, collectionID).Scan(&conflictingID)
		switch {
		case err == nil:
			return ErrCollectionNameConflict
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("sqlite: inspect renamed collection name: %w", err)
		}
		now := s.nowMicros()
		updated, err := tx.ExecContext(ctx, `
			UPDATE collections
			SET name = ?, updated_at = max(updated_at + 1, ?)
			WHERE id = ? AND updated_at = ?
		`, name, now, collectionID, expectedRevision)
		if err != nil {
			return fmt.Errorf("sqlite: rename collection: %w", err)
		}
		if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
			return ErrRevisionConflict
		}
		collection, err = scanCollection(tx.QueryRowContext(ctx, collectionSelect+" WHERE c.id = ?", collectionID))
		if err != nil {
			return fmt.Errorf("sqlite: read renamed collection: %w", err)
		}
		changed = true
		return nil
	})
	if err != nil {
		return Collection{}, false, err
	}
	return collection, changed, nil
}

// DeleteCollectionExpected removes only the collection and its membership
// edges. Documents remain intact. A missing collection is an idempotent
// deleted=false result; a present collection requires the exact revision.
func (s *Store) DeleteCollectionExpected(ctx context.Context, collectionID string, expectedRevision int64) (bool, error) {
	if err := validateIdentifier("collection id", collectionID); err != nil {
		return false, err
	}
	if expectedRevision < 0 {
		return false, errors.New("sqlite: expected collection revision must not be negative")
	}
	deleted := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var currentRevision int64
		err := tx.QueryRowContext(ctx, `
			SELECT updated_at FROM collections WHERE id = ?
		`, collectionID).Scan(&currentRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sqlite: read collection before deletion: %w", err)
		}
		if currentRevision != expectedRevision {
			return ErrRevisionConflict
		}
		result, err := tx.ExecContext(ctx, `
			DELETE FROM collections WHERE id = ? AND updated_at = ?
		`, collectionID, expectedRevision)
		if err != nil {
			return fmt.Errorf("sqlite: delete collection: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("sqlite: count deleted collections: %w", err)
		}
		if rows != 1 {
			return ErrRevisionConflict
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// MemberCount intentionally counts only active documents. Trashed and
// purge-pending documents cannot participate in Search or Ask, so counting
// their retained membership edges would make a product-empty collection look
// usable. Restoring a document makes it count again without rewriting the edge.
const collectionSelect = `
	SELECT c.id, c.name,
		(
			SELECT count(*)
			FROM collection_documents AS cd
			JOIN documents AS d ON d.id = cd.document_id
			WHERE cd.collection_id = c.id AND d.status = 'active'
		),
		c.created_at, c.updated_at
	FROM collections AS c`

func scanCollection(row scanner) (Collection, error) {
	var collection Collection
	var createdAt, updatedAt int64
	if err := row.Scan(&collection.ID, &collection.Name, &collection.MemberCount, &createdAt, &updatedAt); err != nil {
		return Collection{}, err
	}
	collection.CreatedAt = time.UnixMicro(createdAt).UTC()
	collection.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	collection.Revision = updatedAt
	return collection, nil
}
