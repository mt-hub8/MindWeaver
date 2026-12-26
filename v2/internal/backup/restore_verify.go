package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/ncruces/go-sqlite3"
	sqliteDriver "github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

func verifyRestoredVaultRoot(
	ctx context.Context,
	root *retainedDirectory,
	commitment restoredVaultCommitment,
) error {
	if ctx == nil {
		return errors.New("backup: nil restored Vault verification context")
	}
	if err := validateManifest(Manifest{
		FormatVersion:       FormatVersion,
		SchemaVersion:       commitment.schemaVersion,
		CreatedAtUnixMicros: 1,
		Database:            commitment.database,
		Blobs:               commitment.blobs,
	}); err != nil {
		return fmt.Errorf("backup: invalid restored Vault commitment: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyExactRestoredVaultTreeRoot(ctx, root, commitment.blobs); err != nil {
		return err
	}
	// Publication verification is deliberately byte-only and retained-root
	// relative. SQLite qualification happened while the directory was still
	// private staging; equality with this frozen artifact transfers that result
	// without reopening the published path or permitting SQLite sidecar writes.
	if err := verifyRootArtifact(ctx, root, commitment.database); err != nil {
		return fmt.Errorf("backup: restored database: %w", err)
	}
	for _, artifact := range commitment.blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verifyRootArtifact(ctx, root, artifact); err != nil {
			return fmt.Errorf("backup: restored blob %s: %w", artifact.BlobID, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return verifyExactRestoredVaultTreeRoot(ctx, root, commitment.blobs)
}

func qualifyRestoredVaultRoot(
	ctx context.Context,
	root *retainedDirectory,
	schemaVersion int,
	blobs []Artifact,
) error {
	if ctx == nil {
		return errors.New("backup: nil restored Vault qualification context")
	}
	if schemaVersion < 1 || blobs == nil {
		return errors.New("backup: invalid restored Vault qualification input")
	}
	if err := verifyExactRestoredVaultTreeRoot(ctx, root, blobs); err != nil {
		return err
	}
	if err := qualifyRestoredDatabaseRoot(ctx, root, schemaVersion, blobs); err != nil {
		return err
	}
	if err := removeSQLiteSidecarsRoot(root, databasePath); err != nil {
		return fmt.Errorf("backup: remove database qualification sidecars: %w", err)
	}
	for _, artifact := range blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verifyRootArtifact(ctx, root, artifact); err != nil {
			return fmt.Errorf("backup: restored blob %s: %w", artifact.BlobID, err)
		}
	}
	return verifyExactRestoredVaultTreeRoot(ctx, root, blobs)
}

// qualifyRestoredDatabaseRoot is staging-only. It may use SQLite's path-based
// API and FTS special integrity command because the result is followed by a
// close, sidecar removal, and a retained-root byte commitment before publish.
func qualifyRestoredDatabaseRoot(
	ctx context.Context,
	root *retainedDirectory,
	schemaVersion int,
	blobs []Artifact,
) (resultErr error) {
	if err := root.verifyPath(); err != nil {
		return fmt.Errorf("backup: restored Vault root path changed: %w", err)
	}
	identityFile, identityInfo, err := openRootRegularFile(root, databasePath)
	if err != nil {
		return fmt.Errorf("backup: open restored database identity: %w", err)
	}
	defer func() {
		resultErr = errors.Join(resultErr, identityFile.Close())
	}()
	databaseFile := filepath.Join(root.path, filepath.FromSlash(databasePath))
	version, err := store.InspectSchemaVersion(ctx, databaseFile)
	if err != nil {
		return err
	}
	if version != schemaVersion {
		return fmt.Errorf(
			"backup: restored database schema %d differs from committed schema %d",
			version,
			schemaVersion,
		)
	}
	dsn, err := verificationSQLiteURI(databaseFile)
	if err != nil {
		return err
	}
	database, err := sqliteDriver.Open(dsn, func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(5 * time.Second); err != nil {
			return err
		}
		if err := connection.Exec("PRAGMA trusted_schema=OFF"); err != nil {
			return err
		}
		if err := fts5.Register(connection); err != nil {
			return err
		}
		return connection.Exec("PRAGMA query_only=ON")
	})
	if err != nil {
		return fmt.Errorf("backup: open restored database read-only: %w", err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return fmt.Errorf("backup: connect restored database read-only: %w", err)
	}
	integrityErr := verifySQLiteIntegrityWithoutPersistentWrites(ctx, database)
	canonicalErr := store.CheckCanonicalConsistency(ctx, database)
	referencesErr := verifyRestoredBlobReferences(ctx, database, blobs)
	closeErr := database.Close()
	finalInfo, finalInfoErr := identityFile.Stat()
	stableErr := verifyOpenedRootFile(root, databasePath, identityFile, identityInfo)
	rootErr := root.verifyPath()
	var mutationErr error
	if finalInfoErr == nil && !finalInfo.ModTime().Equal(identityInfo.ModTime()) {
		mutationErr = errors.New("backup: restored database verification changed the database file")
	}
	if err := errors.Join(
		integrityErr,
		canonicalErr,
		referencesErr,
		closeErr,
		finalInfoErr,
		stableErr,
		rootErr,
		mutationErr,
	); err != nil {
		return fmt.Errorf("backup: verify restored database: %w", err)
	}
	return nil
}

func verifySQLiteIntegrityWithoutPersistentWrites(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("backup: run restored database integrity check: %w", err)
	}
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			_ = rows.Close()
			return err
		}
		if result != "ok" {
			_ = rows.Close()
			return fmt.Errorf("backup: restored database integrity check failed: %s", result)
		}
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	foreign, err := database.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("backup: run restored database foreign-key check: %w", err)
	}
	if foreign.Next() {
		_ = foreign.Close()
		return errors.New("backup: restored database foreign-key check failed")
	}
	err = errors.Join(foreign.Err(), foreign.Close())
	if err != nil {
		return err
	}
	if _, err := database.ExecContext(ctx, "PRAGMA query_only=OFF"); err != nil {
		return fmt.Errorf("backup: enable isolated FTS integrity command: %w", err)
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO chunks_fts(chunks_fts, rank) VALUES('integrity-check', 1)
	`); err != nil {
		return fmt.Errorf("backup: restored database FTS integrity check failed: %w", err)
	}
	if _, err := database.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return fmt.Errorf("backup: restore read-only database verification mode: %w", err)
	}
	return nil
}

func verifyRestoredBlobReferences(ctx context.Context, database *sql.DB, expected []Artifact) error {
	rows, err := database.QueryContext(ctx, `
		SELECT DISTINCT source_blob_id
		FROM document_revisions
		WHERE source_blob_id IS NOT NULL
		ORDER BY source_blob_id
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			return err
		}
		if index >= len(expected) || reference != expected[index].BlobID {
			return errors.New("backup: restored database blob reachability differs from commitment")
		}
		index++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if index != len(expected) {
		return errors.New("backup: restored database blob reachability differs from commitment")
	}
	return nil
}

func verificationSQLiteURI(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	segments := strings.Split(filepath.ToSlash(abs), "/")
	for index := range segments {
		segments[index] = url.PathEscape(segments[index])
	}
	return (&url.URL{
		Scheme:   "file",
		Opaque:   strings.Join(segments, "/"),
		RawQuery: "mode=rw",
	}).String(), nil
}
