package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	// IngestDocumentJobKind is the only durable work kind used by the first
	// knowledge-workbench slice.
	IngestDocumentJobKind = "INGEST_DOCUMENT"

	maxIdempotencyKeyBytes = 256
	maxDocumentTitleBytes  = 1024
	maxSourceFilenameBytes = 1024
	maxSourceBytes         = 32 << 20
	maxIngestionChunks     = 10_000
	maxChunkContentBytes   = 64 << 10
	maxCommittedChunkBytes = 48 << 20
)

var (
	// ErrIdempotencyConflict means a key was already used for different input.
	ErrIdempotencyConflict = errors.New("sqlite: idempotency key was already used for a different request")
	// ErrIngestionState means durable ingestion relationships are inconsistent
	// or a revision is no longer eligible for activation.
	ErrIngestionState = errors.New("sqlite: invalid document ingestion state")
	// ErrRevisionConflict means an optimistic write was based on an obsolete
	// document or collection projection.
	ErrRevisionConflict = errors.New("sqlite: revision conflict")
	// ErrCollectionNameConflict means a different durable collection already
	// owns the case-insensitive display name.
	ErrCollectionNameConflict = errors.New("sqlite: collection name conflict")
	// ErrIngestionRetryConflict means the current ingestion has already
	// succeeded or is in a transient state that cannot safely be reset.
	ErrIngestionRetryConflict = errors.New("sqlite: document ingestion cannot be retried")
)

// Document is the minimal list/detail projection for the local workbench.
type Document struct {
	ID                   string
	Title                string
	MediaType            string
	Status               string
	ActiveRevisionID     string
	IngestionJobID       string
	IngestionStatus      JobStatus
	IngestionErrorCode   string
	IngestionAttempt     int
	IngestionMaxAttempts int
	CreatedAt            time.Time
	UpdatedAt            time.Time
	Revision             int64
}

// DocumentCursor is the exact keyset position for newest-first catalog reads.
type DocumentCursor struct {
	CreatedAt time.Time
	ID        string
}

// DocumentPage is one bounded stable catalog page.
type DocumentPage struct {
	Documents []Document
	Next      *DocumentCursor
}

// GetDocument reads one document and its optional active revision.
func (s *Store) GetDocument(ctx context.Context, id string) (Document, error) {
	if err := validateIdentifier("document id", id); err != nil {
		return Document{}, err
	}
	document, err := scanDocument(s.db.QueryRowContext(ctx, documentSelect+" WHERE d.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Document{}, ErrNotFound
	}
	if err != nil {
		return Document{}, fmt.Errorf("sqlite: get document: %w", err)
	}
	return document, nil
}

// ListDocuments preserves the original one-page convenience. Product clients
// use ListDocumentsPage so catalogs larger than 100 are never silently cut off.
func (s *Store) ListDocuments(ctx context.Context, limit int) ([]Document, error) {
	page, err := s.ListDocumentsPage(ctx, limit, nil)
	return page.Documents, err
}

// ListDocumentsPage returns a bounded keyset page ordered exactly by
// (created_at DESC, id ASC). Inserts newer than the cursor do not duplicate or
// displace rows in later pages, and deleting the anchor does not invalidate it.
func (s *Store) ListDocumentsPage(ctx context.Context, limit int, after *DocumentCursor) (DocumentPage, error) {
	if err := validateCatalogLimit("document", limit); err != nil {
		return DocumentPage{}, err
	}
	query := documentSelect
	args := make([]any, 0, 3)
	if after != nil {
		stamp, err := validateCatalogCursor("document", after.CreatedAt, after.ID)
		if err != nil {
			return DocumentPage{}, err
		}
		query += " WHERE (d.created_at < ? OR (d.created_at = ? AND d.id > ?))"
		args = append(args, stamp, stamp, after.ID)
	}
	query += " ORDER BY d.created_at DESC, d.id ASC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return DocumentPage{}, fmt.Errorf("sqlite: list documents: %w", err)
	}
	defer rows.Close()
	documents := make([]Document, 0, limit+1)
	for rows.Next() {
		document, err := scanDocument(rows)
		if err != nil {
			return DocumentPage{}, fmt.Errorf("sqlite: scan document: %w", err)
		}
		documents = append(documents, document)
	}
	if err := rows.Err(); err != nil {
		return DocumentPage{}, fmt.Errorf("sqlite: iterate documents: %w", err)
	}
	page := DocumentPage{Documents: documents}
	if len(page.Documents) > limit {
		page.Documents = page.Documents[:limit]
		last := page.Documents[len(page.Documents)-1]
		page.Next = &DocumentCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return page, nil
}

const documentProjectionColumns = `
	d.id, d.title, d.media_type, d.status, r.id,
	coalesce(i.job_id, ''), coalesce(j.status, ''), coalesce(j.error_code, ''),
	coalesce(j.attempt, 0), coalesce(j.max_attempts, 0),
	d.created_at, d.updated_at`

const documentProjectionJoins = `
	LEFT JOIN document_revisions AS r
		ON r.document_id = d.id AND r.is_active = 1
	LEFT JOIN document_ingestions AS i ON i.job_id = (
		SELECT latest_i.job_id
		FROM document_ingestions AS latest_i
		JOIN document_revisions AS latest_r
			ON latest_r.document_id = latest_i.document_id
			AND latest_r.id = latest_i.revision_id
		WHERE latest_i.document_id = d.id
		ORDER BY latest_r.revision_no DESC, latest_i.created_at DESC, latest_i.job_id DESC
		LIMIT 1
	)
	LEFT JOIN jobs AS j ON j.id = i.job_id AND j.kind = 'INGEST_DOCUMENT'`

const documentSelect = `SELECT ` + documentProjectionColumns + ` FROM documents AS d ` + documentProjectionJoins

func scanDocument(row scanner) (Document, error) {
	var document Document
	var revision sql.NullString
	var createdAt, updatedAt int64
	err := row.Scan(&document.ID, &document.Title, &document.MediaType, &document.Status,
		&revision, &document.IngestionJobID, &document.IngestionStatus,
		&document.IngestionErrorCode, &document.IngestionAttempt,
		&document.IngestionMaxAttempts, &createdAt, &updatedAt)
	if err != nil {
		return Document{}, err
	}
	document.ActiveRevisionID = revision.String
	document.CreatedAt = time.UnixMicro(createdAt).UTC()
	document.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	document.Revision = updatedAt
	return document, nil
}
