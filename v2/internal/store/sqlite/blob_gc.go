package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PendingBlobDelete is a retryable orphan candidate, not deletion proof.
type PendingBlobDelete struct {
	BlobID        string
	Attempts      int
	LastErrorCode string
}

// QueueBlobGCCandidate durably records one content address that must be
// resolved against the live reference graph. The row is an idempotent address
// queue entry, not evidence that a purge occurred or that deletion is safe.
func (s *Store) QueueBlobGCCandidate(ctx context.Context, blobID string) error {
	if ctx == nil {
		return errors.New("sqlite: nil blob GC candidate context")
	}
	if !validBlobAddress(blobID) {
		return errors.New("sqlite: invalid blob address")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		now := s.nowMicros()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO blob_gc_candidates(
				blob_id, attempts, last_error_code, queued_at, updated_at
			) VALUES (?, 0, NULL, ?, ?)
			ON CONFLICT(blob_id) DO NOTHING
		`, blobID, now, now); err != nil {
			return fmt.Errorf("sqlite: queue blob GC candidate: %w", err)
		}
		return nil
	})
}

// PendingBlobDeletes returns a bounded oldest-first retry page.
func (s *Store) PendingBlobDeletes(ctx context.Context, limit int) ([]PendingBlobDelete, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("sqlite: blob delete limit must be between 1 and 1000")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT blob_id, attempts, coalesce(last_error_code, '')
		FROM blob_gc_candidates
		ORDER BY updated_at, blob_id LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list pending blob deletes: %w", err)
	}
	defer rows.Close()
	items := make([]PendingBlobDelete, 0)
	for rows.Next() {
		var item PendingBlobDelete
		if err := rows.Scan(&item.BlobID, &item.Attempts, &item.LastErrorCode); err != nil {
			return nil, fmt.Errorf("sqlite: scan pending blob delete: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: iterate pending blob deletes: %w", err)
	}
	return items, nil
}

// CompleteBlobDelete removes a retry candidate after either deleting the
// object or proving that another live database row still references it.
func (s *Store) CompleteBlobDelete(ctx context.Context, blobID string) error {
	if !validBlobAddress(blobID) {
		return errors.New("sqlite: invalid blob address")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		return resolveBlobGCCandidateTx(ctx, tx, blobID)
	})
}

// resolveBlobGCCandidateTx closes the shared address queue entry after either
// object deletion or proof of a live reference. Deleting the candidate also
// cascades any purge binding for that address, so empty current purge records
// must be removed in the same transaction.
func resolveBlobGCCandidateTx(ctx context.Context, tx *sql.Tx, blobID string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM blob_gc_candidates WHERE blob_id = ?", blobID); err != nil {
		return fmt.Errorf("sqlite: resolve blob GC candidate: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM document_purges
		WHERE NOT EXISTS (
			SELECT 1 FROM document_purge_blobs AS b
			WHERE b.document_id = document_purges.document_id
		)
	`); err != nil {
		return fmt.Errorf("sqlite: close resolved document purge: %w", err)
	}
	return nil
}

// RecordBlobDeleteFailure keeps a safe, bounded diagnostic for retry.
func (s *Store) RecordBlobDeleteFailure(ctx context.Context, blobID, code string) error {
	if !validBlobAddress(blobID) || !validSafeCode(code) {
		return errors.New("sqlite: invalid blob delete failure")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		now := s.nowMicros()
		result, err := tx.ExecContext(ctx, `
			UPDATE blob_gc_candidates
			SET attempts = attempts + 1, last_error_code = ?, updated_at = max(updated_at, ?)
			WHERE blob_id = ?
		`, code, now, blobID)
		if err != nil {
			return fmt.Errorf("sqlite: record blob delete failure: %w", err)
		}
		if rows, err := result.RowsAffected(); err != nil || rows != 1 {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE document_purges
			SET status = 'failed', last_error_code = ?, updated_at = max(updated_at, ?)
			WHERE document_id IN (
				SELECT document_id FROM document_purge_blobs WHERE blob_id = ?
			)
		`, code, now, blobID); err != nil {
			return fmt.Errorf("sqlite: record document purge failure: %w", err)
		}
		return nil
	})
}
