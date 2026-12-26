package v1_test

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
)

func assertProductionPackages(t *testing.T, root string, surface contract.Surface) map[string]commandProductionInventory {
	t.Helper()
	if !reflect.DeepEqual(surface.ProductionDiscovery.EvidenceOnlyMainPackages, []string{"qualification/pdf/adversarialprobe", "qualification/runtime/pdfblocker", "tests/browser/runner"}) ||
		!reflect.DeepEqual(surface.ProductionDiscovery.LibraryRoots, []string{"internal", "platform"}) ||
		!reflect.DeepEqual(surface.ProductionDiscovery.ExcludedFileSuffixes, []string{"_test.go"}) ||
		!reflect.DeepEqual(surface.ProductionDiscovery.ExcludedRootPrefixes, []string{"docs", "openapi", "qualification", "release", "testdata", "tests"}) {
		t.Fatal("production discovery policy drift")
	}
	commandNames := make([]string, 0, len(surface.Commands))
	commandContracts := make(map[string]contract.SurfaceCommand, len(surface.Commands))
	for _, command := range surface.Commands {
		commandNames = append(commandNames, command.Name)
		commandContracts[command.Name] = command
	}
	inventories := make(map[string]commandProductionInventory, len(commandNames))
	packageUnion := map[string]struct{}{}
	moduleUnion := map[string]struct{}{}
	for _, commandName := range commandNames {
		inventory, err := inspectCommandProduction(root, surface.Module, commandName, surface.ProductionDiscovery.LibraryRoots, surface.ProductionDiscovery.ExcludedRootPrefixes)
		if err != nil {
			t.Fatal(err)
		}
		command := commandContracts[commandName]
		if !reflect.DeepEqual(inventory.packages, command.Packages) {
			t.Fatalf("command %s packages = %#v, contract = %#v", commandName, inventory.packages, command.Packages)
		}
		if !reflect.DeepEqual(inventory.externalModules, command.ExternalModules) {
			t.Fatalf("command %s external modules = %#v, contract = %#v", commandName, inventory.externalModules, command.ExternalModules)
		}
		if inventory.sourceDigest != command.SourceManifestSHA256 {
			t.Fatalf("command %s transitive source manifest SHA-256 = %s, contract = %s", commandName, inventory.sourceDigest, command.SourceManifestSHA256)
		}
		inventories[commandName] = inventory
		for _, packagePath := range inventory.packages {
			packageUnion[packagePath] = struct{}{}
		}
		for _, module := range inventory.externalModules {
			moduleUnion[module] = struct{}{}
		}
	}
	actual := sortedKeys(packageUnion)
	if !reflect.DeepEqual(actual, surface.Packages) {
		t.Fatalf("production packages = %#v, contract = %#v", actual, surface.Packages)
	}
	externalModules := sortedKeys(moduleUnion)
	if !reflect.DeepEqual(externalModules, surface.ProductionDiscovery.ExternalModules) {
		t.Fatalf("external production modules = %#v, contract = %#v", externalModules, surface.ProductionDiscovery.ExternalModules)
	}
	actualMains, err := moduleMainPackages(root, surface.Module)
	if err != nil {
		t.Fatal(err)
	}
	expectedMains := append([]string(nil), surface.ProductionDiscovery.EvidenceOnlyMainPackages...)
	for _, command := range commandNames {
		expectedMains = append(expectedMains, "cmd/"+command)
	}
	sort.Strings(expectedMains)
	if !reflect.DeepEqual(actualMains, expectedMains) {
		t.Fatalf("module main packages = %#v, exact command/evidence allowlist = %#v", actualMains, expectedMains)
	}
	allSourceMains, err := sourceMainPackages(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(allSourceMains, expectedMains) {
		t.Fatalf("all source main packages = %#v, exact command/evidence allowlist = %#v", allSourceMains, expectedMains)
	}
	return inventories
}

func assertNoLegacyMigrationSurface(t *testing.T, root string, inventories map[string]commandProductionInventory) {
	t.Helper()
	if err := legacyMigrationSurfaceError(root); err != nil {
		t.Fatal(err)
	}
	if err := legacyMigrationSelectedFileError(inventories); err != nil {
		t.Fatal(err)
	}
}

var legacyMigrationTokens = [][]byte{
	[]byte("mindweaver-migrate"),
	[]byte("mindweaver-neutral-export"),
	[]byte("mindweaver-neutral-export/v1"),
	[]byte("legacyimport"),
	[]byte("legacy_import"),
	[]byte("legacy_ollama_intents"),
	[]byte("legacy_ollama_reconfigure_required"),
	[]byte("007_legacy_import"),
}

func legacyMigrationSurfaceError(root string) error {
	for _, relative := range []string{
		"migration",
		"internal/migration",
		"cmd/mindweaver-migrate",
		"internal/store/sqlite/legacy_import.go",
		"internal/store/sqlite/legacy_import_test.go",
		"internal/store/sqlite/migrations/007_legacy_import.sql",
	} {
		path := filepath.Join(root, filepath.FromSlash(relative))
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("legacy migration surface exists: %s", relative)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect forbidden legacy migration surface %s: %w", relative, err)
		}
	}

	for _, relative := range []string{"cmd", "internal", "platform"} {
		base := filepath.Join(root, relative)
		err := filepath.WalkDir(base, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("production source tree contains link: %s", filepath.ToSlash(path))
			}
			if entry.IsDir() {
				return nil
			}
			lowerName := strings.ToLower(entry.Name())
			if strings.HasPrefix(lowerName, "legacy_import") {
				return fmt.Errorf("legacy import adapter exists: %s", filepath.ToSlash(path))
			}
			if filepath.Ext(lowerName) != ".go" && filepath.Ext(lowerName) != ".sql" {
				return nil
			}
			if strings.HasSuffix(lowerName, "_test.go") {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() > 4<<20 {
				return fmt.Errorf("production source exceeds absence-scan bound: %s", filepath.ToSlash(path))
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if forbidden, found := legacyMigrationToken(contents); found {
				return fmt.Errorf("legacy migration token %q exists in %s", forbidden, filepath.ToSlash(path))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func legacyMigrationSelectedFileError(inventories map[string]commandProductionInventory) error {
	seen := map[string]string{}
	for _, inventory := range inventories {
		for _, file := range inventory.selectedFiles {
			if previous, exists := seen[file.relative]; exists {
				if previous != file.digest {
					return errors.New("selected production file identity differs between commands")
				}
				continue
			}
			seen[file.relative] = file.digest
			if forbidden, found := legacyMigrationToken(file.contents); found {
				return fmt.Errorf("selected production file contains legacy migration token %q", forbidden)
			}
		}
	}
	return nil
}

func legacyMigrationToken(contents []byte) ([]byte, bool) {
	folded := append([]byte(nil), contents...)
	for index, value := range folded {
		if value >= 'A' && value <= 'Z' {
			folded[index] = value + ('a' - 'A')
		}
	}
	for _, forbidden := range legacyMigrationTokens {
		if bytes.Contains(folded, forbidden) {
			return forbidden, true
		}
	}
	return nil, false
}

func TestLegacyMigrationAbsenceGateRejectsForbiddenSurfaces(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		relative string
		contents string
	}{
		{name: "root package", relative: "migration/neutral.go", contents: "package migration\n"},
		{name: "internal package", relative: "internal/migration/import.go", contents: "package migration\n"},
		{name: "command", relative: "cmd/mindweaver-migrate/main.go", contents: "package main\n"},
		{name: "adapter case variant", relative: "internal/store/sqlite/Legacy_Import_Adapter.go", contents: "package sqlite\n"},
		{name: "schema", relative: "internal/store/sqlite/migrations/007_legacy_import.sql", contents: "SELECT 1;\n"},
		{name: "migrate command token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"mindweaver-migrate\"\n"},
		{name: "neutral exporter token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"mindweaver-neutral-export/v1\"\n"},
		{name: "legacy importer token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"legacyimport\"\n"},
		{name: "legacy table token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"legacy_imports\"\n"},
		{name: "legacy table token mixed case", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"Legacy_Import\"\n"},
		{name: "legacy Ollama table token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"legacy_ollama_intents\"\n"},
		{name: "legacy reconfigure token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"LEGACY_OLLAMA_RECONFIGURE_REQUIRED\"\n"},
		{name: "legacy schema token", relative: "internal/store/sqlite/token.go", contents: "package sqlite\nconst stale = \"007_legacy_import\"\n"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for _, directory := range []string{"cmd", "internal", "platform"} {
				if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, filepath.FromSlash(test.relative))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := legacyMigrationSurfaceError(root); err == nil {
				t.Fatal("forbidden legacy migration surface unexpectedly passed")
			}
		})
	}
}

func assertCommandSurface(t *testing.T, root string, surface contract.Surface, inventories map[string]commandProductionInventory) {
	t.Helper()
	if len(surface.Commands) != 2 || surface.Commands[0].Name != "mindweaver" || surface.Commands[1].Name != "mindweaver-pdf" {
		t.Fatalf("command contract must contain exactly mindweaver and mindweaver-pdf, got %#v", surface.Commands)
	}
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	var actualNames []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			t.Fatalf("cmd root contains a non-directory or linked entry: %s", entry.Name())
		}
		actualNames = append(actualNames, entry.Name())
	}
	sort.Strings(actualNames)
	wantNames := make([]string, 0, len(surface.Commands))
	for _, command := range surface.Commands {
		wantNames = append(wantNames, command.Name)
	}
	if !reflect.DeepEqual(actualNames, wantNames) {
		t.Fatalf("command packages = %#v, contract = %#v", actualNames, wantNames)
	}
	mainSource := filepath.Join(root, "cmd", "mindweaver", "main.go")
	verbs := switchStringCases(t, mainSource, "run")
	nested := map[string][]string{
		"codex":    switchStringCases(t, filepath.Join(root, "cmd", "mindweaver", "codex.go"), "runCodex"),
		"config":   switchStringCases(t, mainSource, "runConfig"),
		"recovery": switchStringCases(t, filepath.Join(root, "cmd", "mindweaver", "recovery.go"), "runRecovery"),
	}
	for _, command := range surface.Commands {
		if _, exists := inventories[command.Name]; !exists {
			t.Fatalf("command %s lacks a production inventory", command.Name)
		}
		if command.Name != "mindweaver" {
			if command.Public || len(command.Verbs) != 0 || len(command.Aliases) != 0 || len(command.NestedVerbs) != 0 {
				t.Fatal("internal PDF helper must not expose user command verbs")
			}
			continue
		}
		if !command.Public || command.DefaultVerb != "serve" || !bytes.Contains(mustRead(t, mainSource), []byte("if len(args) == 0 {\n\t\treturn runServe")) {
			t.Fatal("mindweaver default command drift")
		}
		aliases := []string{}
		publicVerbs := []string{}
		for _, verb := range verbs {
			if strings.HasPrefix(verb, "-") {
				aliases = append(aliases, verb)
			} else {
				publicVerbs = append(publicVerbs, verb)
			}
		}
		sort.Strings(aliases)
		sort.Strings(publicVerbs)
		if !reflect.DeepEqual(aliases, command.Aliases) || !reflect.DeepEqual(publicVerbs, command.Verbs) || !reflect.DeepEqual(nested, command.NestedVerbs) {
			t.Fatalf("mindweaver verbs = %#v/%#v/%#v, contract = %#v/%#v/%#v", publicVerbs, aliases, nested, command.Verbs, command.Aliases, command.NestedVerbs)
		}
	}
}

func switchStringCases(t *testing.T, filename, functionName string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filename, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]struct{}{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != functionName {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			clause, ok := node.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expression := range clause.List {
				literal, ok := expression.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				set[value] = struct{}{}
			}
			return true
		})
	}
	return sortedKeys(set)
}

func assertNoLaterSurface(t *testing.T, surface contract.Surface) {
	t.Helper()
	forbidden := make(map[string]struct{}, len(surface.ForbiddenSegments))
	for _, segment := range surface.ForbiddenSegments {
		forbidden[segment] = struct{}{}
	}
	check := func(kind, value string) {
		for _, segment := range strings.FieldsFunc(strings.ToLower(value), func(character rune) bool {
			return (character < 'a' || character > 'z') && (character < '0' || character > '9')
		}) {
			if _, banned := forbidden[segment]; banned {
				t.Errorf("%s %q contains forbidden LATER segment %q", kind, value, segment)
			}
		}
	}
	for _, packagePath := range surface.Packages {
		check("package", packagePath)
	}
	for _, route := range surface.Routes {
		check("route", route.Path)
		check("operation", route.OperationID)
	}
	for _, table := range surface.Tables {
		check("table", table)
	}
	for _, migration := range surface.Migrations {
		check("migration", migration)
	}
	for _, command := range surface.Commands {
		check("command", command.Name)
		for _, verb := range command.Verbs {
			check("command verb", verb)
		}
		for _, verbs := range command.NestedVerbs {
			for _, verb := range verbs {
				check("nested command verb", verb)
			}
		}
	}
}
