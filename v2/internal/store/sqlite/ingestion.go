package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// CreateDocumentUploadParams is the complete bounded write set for accepting
// one immutable source. All identities are caller generated, but the database
// transaction is the authority that ties them together.
type CreateDocumentUploadParams struct {
	IdempotencyKey string
	RequestHash    string
	DocumentID     string
	RevisionID     string
	JobID          string
	Title          string
	MediaType      string
	SourceBlobID   string
	SourceSize     int64
	SourceFilename string
	SourceFormat   string
	JobPayloadJSON string
}

// DocumentUpload identifies one accepted document, its source revision, and
// its durable ingestion job.
type DocumentUpload struct {
	DocumentID string
	RevisionID string
	JobID      string
}

// IngestionSource is source truth read from the relational record, never from
// the job payload.
type IngestionSource struct {
	DocumentID string
	RevisionID string
	JobID      string
	BlobID     string
	Size       int64
	Filename   string
	Format     string
}

// IngestionChunk is one bounded deterministic chunk ready for an atomic
// activation commit.
type IngestionChunk struct {
	ID      string
	Ordinal int
	Content string
	Digest  string
}

// CreateDocumentUpload atomically creates an active lifecycle document, an
// inactive first revision, its queued job, and the dedicated idempotency/source
// relation. Replaying the same key and request hash returns the original IDs.
func (s *Store) CreateDocumentUpload(ctx context.Context, params CreateDocumentUploadParams) (DocumentUpload, bool, error) {
	if err := validateDocumentUpload(params); err != nil {
		return DocumentUpload{}, false, err
	}
	if params.JobPayloadJSON == "" {
		params.JobPayloadJSON = "{}"
	}
	if len(params.JobPayloadJSON) > maxJobPayloadBytes || !json.Valid([]byte(params.JobPayloadJSON)) {
		return DocumentUpload{}, false, errors.New("sqlite: invalid document ingestion job payload")
	}

	var result DocumentUpload
	created := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var appliedHash, appliedSourceBlobID string
		err := tx.QueryRowContext(ctx, `
			SELECT request_hash, document_id, revision_id, job_id, source_blob_id
			FROM document_ingestions
			WHERE idempotency_key = ?
		`, params.IdempotencyKey).Scan(
			&appliedHash, &result.DocumentID, &result.RevisionID, &result.JobID,
			&appliedSourceBlobID,
		)
		switch {
		case err == nil:
			if appliedHash != params.RequestHash {
				return ErrIdempotencyConflict
			}
			if appliedSourceBlobID != params.SourceBlobID {
				return fmt.Errorf("%w: idempotent upload source differs", ErrIngestionState)
			}
			return resolveBlobGCCandidateTx(ctx, tx, params.SourceBlobID)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("sqlite: inspect document idempotency key: %w", err)
		}

		now := s.nowMicros()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO documents(id, title, media_type, status, created_at, updated_at)
			VALUES (?, ?, ?, 'active', ?, ?)
		`, params.DocumentID, params.Title, params.MediaType, now, now); err != nil {
			return fmt.Errorf("sqlite: create document: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO document_revisions(
				id, document_id, revision_no, content_hash, source_blob_id,
				is_active, created_at, activated_at
			) VALUES (?, ?, 1, ?, ?, 0, ?, NULL)
		`, params.RevisionID, params.DocumentID, strings.TrimPrefix(params.SourceBlobID, "sha256:"), params.SourceBlobID, now); err != nil {
			return fmt.Errorf("sqlite: create document revision: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO jobs(
				id, kind, payload_json, status, attempt, max_attempts,
				run_after, created_at, updated_at
			) VALUES (?, ?, ?, 'queued', 0, 3, ?, ?, ?)
		`, params.JobID, IngestDocumentJobKind, params.JobPayloadJSON, now, now, now); err != nil {
			return fmt.Errorf("sqlite: create document ingestion job: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO document_ingestions(
				idempotency_key, request_hash, document_id, revision_id, job_id,
				source_blob_id, source_size, source_filename, source_format, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, params.IdempotencyKey, params.RequestHash, params.DocumentID, params.RevisionID,
			params.JobID, params.SourceBlobID, params.SourceSize, params.SourceFilename,
			params.SourceFormat, now); err != nil {
			return fmt.Errorf("sqlite: record document ingestion: %w", err)
		}
		result = DocumentUpload{DocumentID: params.DocumentID, RevisionID: params.RevisionID, JobID: params.JobID}
		created = true
		return resolveBlobGCCandidateTx(ctx, tx, params.SourceBlobID)
	})
	if err != nil {
		return DocumentUpload{}, false, err
	}
	return result, created, nil
}

// GetIngestionSource resolves a job through its fixed relational record. The
// JSON payload is intentionally not consulted.
func (s *Store) GetIngestionSource(ctx context.Context, jobID string) (IngestionSource, error) {
	if err := validateIdentifier("job id", jobID); err != nil {
		return IngestionSource{}, err
	}
	var source IngestionSource
	err := s.db.QueryRowContext(ctx, `
		SELECT i.document_id, i.revision_id, i.job_id, i.source_blob_id,
			i.source_size, i.source_filename, i.source_format
		FROM document_ingestions AS i
		JOIN jobs AS j ON j.id = i.job_id AND j.kind = ?
		WHERE i.job_id = ?
	`, IngestDocumentJobKind, jobID).Scan(
		&source.DocumentID, &source.RevisionID, &source.JobID, &source.BlobID,
		&source.Size, &source.Filename, &source.Format,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return IngestionSource{}, ErrNotFound
	}
	if err != nil {
		return IngestionSource{}, fmt.Errorf("sqlite: get ingestion source: %w", err)
	}
	return source, nil
}

// ClaimDocumentIngestion claims only the fixed first-release ingestion kind,
// leaving unrelated future work untouched.
func (s *Store) ClaimDocumentIngestion(ctx context.Context, params ClaimParams) (Job, error) {
	if err := validateIdentifier("lease owner", params.Owner); err != nil {
		return Job{}, err
	}
	now := s.nowMicros()
	leaseUntil, err := addLease(now, params.LeaseDuration)
	if err != nil {
		return Job{}, err
	}
	job, err := scanJob(s.db.QueryRowContext(ctx, `
		UPDATE jobs
		SET status = 'running',
			attempt = attempt + 1,
			lease_owner = ?,
			lease_token = lower(hex(randomblob(16))),
			lease_expires_at = ?,
			updated_at = max(?, updated_at),
			error_code = NULL
		WHERE id = (
			SELECT id FROM jobs
			WHERE kind = ? AND status = 'queued' AND cancel_requested = 0
				AND attempt < max_attempts AND run_after <= ?
			ORDER BY run_after, created_at, id LIMIT 1
		)
			AND kind = ? AND status = 'queued' AND cancel_requested = 0
			AND attempt < max_attempts AND run_after <= ?
		RETURNING `+jobColumns,
		params.Owner, leaseUntil, now, IngestDocumentJobKind, now,
		IngestDocumentJobKind, now,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNoRunnableJob
	}
	if err != nil {
		return Job{}, fmt.Errorf("sqlite: claim document ingestion: %w", err)
	}
	return job, nil
}

// CommitIngestion inserts every chunk, changes the active revision, and marks
// the leased job succeeded in one BEGIN IMMEDIATE transaction. A stale,
// cancelled, or expired worker cannot run the write callback.
func (s *Store) CommitIngestion(ctx context.Context, jobID, leaseToken string, chunks []IngestionChunk) error {
	if err := validateIngestionChunks(chunks); err != nil {
		return err
	}
	return s.commitLeased(ctx, jobID, leaseToken, func(tx *sql.Tx) error {
		var documentID, revisionID, status string
		var active int
		err := tx.QueryRowContext(ctx, `
			SELECT i.document_id, i.revision_id, d.status, r.is_active
			FROM document_ingestions AS i
			JOIN documents AS d ON d.id = i.document_id
			JOIN document_revisions AS r
				ON r.document_id = i.document_id AND r.id = i.revision_id
			WHERE i.job_id = ?
		`, jobID).Scan(&documentID, &revisionID, &status, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIngestionState
		}
		if err != nil {
			return fmt.Errorf("read document ingestion relation: %w", err)
		}
		// A soft-deleted document may finish the already-admitted derivation. The
		// shared Search/Ask predicate still excludes it while trashed, and Restore
		// can then reuse the completed revision. purge_pending/missing remains a
		// hard fence because its ownership graph is being removed.
		if (status != "active" && status != "trashed") || active != 0 {
			return ErrIngestionState
		}

		var priorChunks int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM chunks WHERE revision_id = ?", revisionID).Scan(&priorChunks); err != nil {
			return fmt.Errorf("inspect existing ingestion chunks: %w", err)
		}
		if priorChunks != 0 {
			return ErrIngestionState
		}
		now := s.nowMicros()
		for _, chunk := range chunks {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO chunks(id, document_id, revision_id, ordinal, content, created_at)
				VALUES (?, ?, ?, ?, ?, ?)
			`, chunk.ID, documentID, revisionID, chunk.Ordinal, chunk.Content, now); err != nil {
				return fmt.Errorf("insert ingestion chunk %d: %w", chunk.Ordinal, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE document_revisions SET is_active = 0
			WHERE document_id = ? AND is_active = 1
		`, documentID); err != nil {
			return fmt.Errorf("deactivate previous revision: %w", err)
		}
		activation, err := tx.ExecContext(ctx, `
			UPDATE document_revisions
			SET is_active = 1, activated_at = ?
			WHERE document_id = ? AND id = ? AND is_active = 0
		`, now, documentID, revisionID)
		if err != nil {
			return fmt.Errorf("activate document revision: %w", err)
		}
		count, err := activation.RowsAffected()
		if err != nil || count != 1 {
			return ErrIngestionState
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE documents SET updated_at = max(updated_at + 1, ?) WHERE id = ?
		`, now, documentID); err != nil {
			return fmt.Errorf("update document activation time: %w", err)
		}
		return nil
	})
}

// RetryDocumentIngestionExpected applies the desired runnable state to the
// latest durable ingestion for a document. FAILED and CANCELLED reset the same
// job's consumed attempt budget and advance the document revision atomically.
// QUEUED and uncancelled RUNNING are idempotent replays, so a delayed duplicate
// cannot consume another revision. SUCCEEDED is a conflict because its
// revision has already been committed and must never be ingested twice.
func (s *Store) RetryDocumentIngestionExpected(ctx context.Context, documentID string, expectedRevision int64) (Document, bool, error) {
	if err := validateIdentifier("document id", documentID); err != nil {
		return Document{}, false, err
	}
	if expectedRevision < 0 {
		return Document{}, false, errors.New("sqlite: expected document revision must not be negative")
	}
	var document Document
	changed := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		current, err := scanDocument(tx.QueryRowContext(ctx, documentSelect+" WHERE d.id = ?", documentID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("sqlite: read document for ingestion retry: %w", err)
		}
		if current.Status != "active" && current.Status != "trashed" {
			return ErrIngestionRetryConflict
		}
		if current.IngestionJobID == "" {
			return ErrIngestionState
		}

		switch current.IngestionStatus {
		case JobQueued:
			document = current
			return nil
		case JobRunning:
			var cancelRequested bool
			if err := tx.QueryRowContext(ctx, "SELECT cancel_requested FROM jobs WHERE id = ?", current.IngestionJobID).Scan(&cancelRequested); err != nil {
				return fmt.Errorf("sqlite: inspect running ingestion cancellation: %w", err)
			}
			if cancelRequested {
				return ErrIngestionRetryConflict
			}
			document = current
			return nil
		case JobSucceeded:
			return ErrIngestionRetryConflict
		case JobFailed, JobCancelled:
			if current.Revision != expectedRevision {
				return ErrRevisionConflict
			}
		default:
			return ErrIngestionState
		}

		now := s.nowMicros()
		jobUpdate, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = 'queued', attempt = 0, run_after = ?,
				lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
				cancel_requested = 0, error_code = NULL,
				updated_at = max(updated_at + 1, ?)
			WHERE id = ? AND kind = ? AND status IN ('failed', 'cancelled')
		`, now, now, current.IngestionJobID, IngestDocumentJobKind)
		if err != nil {
			return fmt.Errorf("sqlite: reset document ingestion job: %w", err)
		}
		if rows, err := jobUpdate.RowsAffected(); err != nil || rows != 1 {
			return ErrIngestionRetryConflict
		}
		documentUpdate, err := tx.ExecContext(ctx, `
			UPDATE documents SET updated_at = max(updated_at + 1, ?)
			WHERE id = ? AND updated_at = ? AND status IN ('active', 'trashed')
		`, now, documentID, current.Revision)
		if err != nil {
			return fmt.Errorf("sqlite: advance document ingestion retry revision: %w", err)
		}
		if rows, err := documentUpdate.RowsAffected(); err != nil || rows != 1 {
			return ErrRevisionConflict
		}
		document, err = scanDocument(tx.QueryRowContext(ctx, documentSelect+" WHERE d.id = ?", documentID))
		if err != nil {
			return fmt.Errorf("sqlite: read retried document ingestion: %w", err)
		}
		changed = true
		return nil
	})
	if err != nil {
		return Document{}, false, err
	}
	return document, changed, nil
}

func validateDocumentUpload(params CreateDocumentUploadParams) error {
	for field, value := range map[string]string{
		"document id": params.DocumentID, "revision id": params.RevisionID, "job id": params.JobID,
	} {
		if err := validateIdentifier(field, value); err != nil {
			return err
		}
	}
	if !validOpaqueText(params.IdempotencyKey, maxIdempotencyKeyBytes) {
		return fmt.Errorf("sqlite: idempotency key must contain 1 to %d UTF-8 bytes", maxIdempotencyKeyBytes)
	}
	if !validLowerHex(params.RequestHash, sha256.Size*2) {
		return errors.New("sqlite: request hash must be lowercase SHA-256")
	}
	if !validDisplayText(params.Title, maxDocumentTitleBytes) {
		return fmt.Errorf("sqlite: document title must contain 1 to %d UTF-8 bytes", maxDocumentTitleBytes)
	}
	if params.MediaType != "text/plain" && params.MediaType != "text/markdown" && params.MediaType != "application/pdf" {
		return errors.New("sqlite: media type must be text/plain, text/markdown, or application/pdf")
	}
	if len(params.SourceBlobID) != 71 || !strings.HasPrefix(params.SourceBlobID, "sha256:") ||
		!validLowerHex(strings.TrimPrefix(params.SourceBlobID, "sha256:"), sha256.Size*2) {
		return errors.New("sqlite: source blob id must be canonical SHA-256")
	}
	if params.SourceSize < 0 || params.SourceSize > maxSourceBytes {
		return fmt.Errorf("sqlite: source size must be between 0 and %d bytes", maxSourceBytes)
	}
	if !validSourceFilename(params.SourceFilename) {
		return fmt.Errorf("sqlite: source filename must contain 1 to %d UTF-8 bytes", maxSourceFilenameBytes)
	}
	if params.SourceFormat != "text" && params.SourceFormat != "markdown" && params.SourceFormat != "pdf" {
		return errors.New("sqlite: source format must be text, markdown, or pdf")
	}
	extension := strings.ToLower(filepath.Ext(params.SourceFilename))
	if (params.SourceFormat == "text" && extension != ".txt") ||
		(params.SourceFormat == "markdown" && extension != ".md" && extension != ".markdown") ||
		(params.SourceFormat == "pdf" && extension != ".pdf") {
		return errors.New("sqlite: source filename extension does not match source format")
	}
	if (params.SourceFormat == "text" && params.MediaType != "text/plain") ||
		(params.SourceFormat == "markdown" && params.MediaType != "text/markdown") ||
		(params.SourceFormat == "pdf" && params.MediaType != "application/pdf") {
		return errors.New("sqlite: media type does not match source format")
	}
	return nil
}

func validateIngestionChunks(chunks []IngestionChunk) error {
	if len(chunks) < 1 || len(chunks) > maxIngestionChunks {
		return fmt.Errorf("sqlite: ingestion must contain 1 to %d chunks", maxIngestionChunks)
	}
	total := 0
	for index, chunk := range chunks {
		if err := validateIdentifier("chunk id", chunk.ID); err != nil {
			return err
		}
		if chunk.Ordinal != index {
			return errors.New("sqlite: ingestion chunk ordinals must be contiguous from zero")
		}
		if !utf8.ValidString(chunk.Content) || strings.TrimSpace(chunk.Content) == "" || len(chunk.Content) > maxChunkContentBytes {
			return fmt.Errorf("sqlite: chunk %d content is empty, invalid, or exceeds %d bytes", index, maxChunkContentBytes)
		}
		total += len(chunk.Content)
		if total > maxCommittedChunkBytes {
			return fmt.Errorf("sqlite: committed chunk content exceeds %d bytes", maxCommittedChunkBytes)
		}
		digest := sha256.Sum256([]byte(chunk.Content))
		if chunk.Digest != hex.EncodeToString(digest[:]) {
			return fmt.Errorf("sqlite: chunk %d digest mismatch", index)
		}
	}
	return nil
}
