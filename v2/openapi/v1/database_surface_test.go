package v1_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	sqliteStore "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
)

func assertMigrationsAndTables(t *testing.T, root string, surface contract.Surface) {
	t.Helper()
	directory := filepath.Join(root, "internal", "store", "sqlite", "migrations")
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var migrations []string
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".sql" {
			migrations = append(migrations, entry.Name())
		}
	}
	sort.Strings(migrations)
	if !reflect.DeepEqual(migrations, surface.Migrations) {
		t.Fatalf("migration files = %#v, contract = %#v", migrations, surface.Migrations)
	}
	databasePath := filepath.Join(t.TempDir(), sqliteStore.DatabaseFileName)
	store, err := sqliteStore.Open(context.Background(), databasePath, sqliteStore.Options{Connections: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.IntegrityCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", readOnlySQLiteURI(t, databasePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	actual, err := applicationSchemaTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, surface.Tables) {
		t.Fatalf("fresh SQLite application tables = %#v, contract = %#v", actual, surface.Tables)
	}
}

func readOnlySQLiteURI(t *testing.T, filename string) string {
	t.Helper()
	absolute, err := filepath.Abs(filename)
	if err != nil {
		t.Fatal(err)
	}
	segments := strings.Split(filepath.ToSlash(absolute), "/")
	for index := range segments {
		segments[index] = url.PathEscape(segments[index])
	}
	return (&url.URL{Scheme: "file", Opaque: strings.Join(segments, "/"), RawQuery: "mode=ro"}).String()
}

func applicationSchemaTables(ctx context.Context, db *sql.DB) ([]string, error) {
	entries, err := sqliteSchemaTableEntries(ctx, db)
	if err != nil {
		return nil, err
	}
	return classifyApplicationSchema(entries)
}

type sqliteSchemaTableEntry struct {
	name string
	kind string
}

func sqliteSchemaTableEntries(ctx context.Context, db *sql.DB) ([]sqliteSchemaTableEntry, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, type FROM pragma_table_list WHERE schema = 'main' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]sqliteSchemaTableEntry, 0, 32)
	for rows.Next() {
		if len(entries) >= 256 {
			return nil, errors.New("SQLite schema object count exceeds its bound")
		}
		var entry sqliteSchemaTableEntry
		if err := rows.Scan(&entry.name, &entry.kind); err != nil {
			return nil, err
		}
		if len(entry.name) == 0 || len(entry.name) > 128 || len(entry.kind) == 0 || len(entry.kind) > 16 {
			return nil, errors.New("SQLite schema object identity is outside its bound")
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func classifyApplicationSchema(entries []sqliteSchemaTableEntry) ([]string, error) {
	requiredInternal := map[string]string{
		"sqlite_schema":   "table",
		"sqlite_sequence": "table",
	}
	requiredFTSStorage := map[string]string{
		"chunks_fts_config":  "table",
		"chunks_fts_data":    "table",
		"chunks_fts_docsize": "table",
		"chunks_fts_idx":     "table",
	}
	seen := make(map[string]struct{}, len(entries))
	caseFolded := make(map[string]string, len(entries))
	var tables []string
	for _, entry := range entries {
		if _, duplicate := seen[entry.name]; duplicate {
			return nil, errors.New("SQLite schema contains a duplicate object")
		}
		folded := strings.ToLower(entry.name)
		if previous, collision := caseFolded[folded]; collision && previous != entry.name {
			return nil, errors.New("SQLite schema contains an object-name case collision")
		}
		seen[entry.name] = struct{}{}
		caseFolded[folded] = entry.name
		if requiredKind, internal := requiredInternal[entry.name]; internal {
			if entry.kind != requiredKind {
				return nil, errors.New("SQLite internal object type drift")
			}
			continue
		}
		if strings.HasPrefix(folded, "sqlite_") {
			return nil, errors.New("SQLite internal object set drift")
		}
		if requiredKind, storage := requiredFTSStorage[entry.name]; storage {
			if entry.kind != requiredKind {
				return nil, fmt.Errorf("SQLite FTS storage object %q has type %q", entry.name, entry.kind)
			}
			continue
		}
		if entry.name == "chunks_fts" {
			if entry.kind != "virtual" {
				return nil, errors.New("SQLite FTS table is not virtual")
			}
		} else if entry.kind != "table" {
			return nil, errors.New("SQLite application object type drift")
		}
		tables = append(tables, entry.name)
	}
	for name := range requiredInternal {
		if _, exists := seen[name]; !exists {
			return nil, errors.New("SQLite internal object set is incomplete")
		}
	}
	for name := range requiredFTSStorage {
		if _, exists := seen[name]; !exists {
			return nil, errors.New("SQLite FTS storage object set is incomplete")
		}
	}
	if _, exists := seen["chunks_fts"]; !exists {
		return nil, errors.New("SQLite FTS virtual table is absent")
	}
	sort.Strings(tables)
	return tables, nil
}

func TestApplicationSchemaTablesIncludesQuotedIdentifiers(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE "agent_runs" (id INTEGER PRIMARY KEY) STRICT`); err != nil {
		t.Fatal(err)
	}
	entries, err := sqliteSchemaTableEntries(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		found = found || entry.name == "agent_runs" && entry.kind == "table"
	}
	if !found {
		t.Fatalf("quoted SQLite table absent from inventory: %#v", entries)
	}
}

func TestApplicationSchemaClassificationFailsClosed(t *testing.T) {
	valid := []sqliteSchemaTableEntry{
		{name: "agent_runs", kind: "table"},
		{name: "chunks_fts", kind: "virtual"},
		{name: "chunks_fts_config", kind: "table"},
		{name: "chunks_fts_data", kind: "table"},
		{name: "chunks_fts_docsize", kind: "table"},
		{name: "chunks_fts_idx", kind: "table"},
		{name: "sqlite_schema", kind: "table"},
		{name: "sqlite_sequence", kind: "table"},
	}
	tables, err := classifyApplicationSchema(valid)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tables, []string{"agent_runs", "chunks_fts"}) {
		t.Fatalf("classified application tables = %#v", tables)
	}
	withUnexpectedContent := append(append([]sqliteSchemaTableEntry(nil), valid...), sqliteSchemaTableEntry{name: "chunks_fts_content", kind: "table"})
	tables, err = classifyApplicationSchema(withUnexpectedContent)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tables, "chunks_fts_content") {
		t.Fatalf("unexpected FTS content table was hidden: %#v", tables)
	}
	for name, mutate := range map[string]func([]sqliteSchemaTableEntry) []sqliteSchemaTableEntry{
		"missing FTS storage": func(entries []sqliteSchemaTableEntry) []sqliteSchemaTableEntry {
			return append(entries[:2], entries[3:]...)
		},
		"reported shadow type drift": func(entries []sqliteSchemaTableEntry) []sqliteSchemaTableEntry {
			entries[2].kind = "shadow"
			return entries
		},
		"unexpected internal table": func(entries []sqliteSchemaTableEntry) []sqliteSchemaTableEntry {
			return append(entries, sqliteSchemaTableEntry{name: "sqlite_hidden", kind: "table"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := append([]sqliteSchemaTableEntry(nil), valid...)
			if _, err := classifyApplicationSchema(mutate(candidate)); err == nil {
				t.Fatal("invalid SQLite schema classification unexpectedly passed")
			}
		})
	}
}
