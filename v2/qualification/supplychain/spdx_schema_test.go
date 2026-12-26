package supplychain

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SPDX 2.3, spdx/spdx-spec@aadf3b0b8dbbabdb4d880b0fc714255fea436ff7.
// Both files are byte-for-byte copies. Validate the checked-in schema locally.
func officialSPDXSchema(t *testing.T, root string) *jsonschema.Schema {
	t.Helper()
	const name = "spdx-2.3/spdx-schema.json"
	expected := map[string]string{
		"spdx-2.3/LICENSE": "ddaec2160900e2dcda683a86274e1d48703dd2a3ea584397299463357b51e949",
		name:               "5f0df4da417edaeba5923e80431d8ac0ac2a16705710e8eb9d6587077c0b6af9",
	}
	var schema []byte
	files := os.DirFS(filepath.Join(root, "qualification", "supplychain", "schemas"))
	err := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		digest, ok := expected[path]
		if !ok || !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected SPDX input %q", path)
		}
		data, err := fs.ReadFile(files, path)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
			return fmt.Errorf("SPDX checksum mismatch for %q", path)
		}
		if path == name {
			schema = data
		}
		delete(expected, path)
		return nil
	})
	if err != nil || len(expected) != 0 {
		t.Fatalf("SPDX schema files: missing %v, error %v", expected, err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(name, doc); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(name)
	if err != nil {
		t.Fatal(err)
	}
	return compiled
}

func assertOfficialSchemaValidation(t *testing.T, root string) {
	t.Helper()
	schema := officialSPDXSchema(t, root)
	f, err := os.Open(filepath.Join(root, "qualification", "supplychain", "testdata", "release-documents", "sbom.spdx.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	document, err := jsonschema.UnmarshalJSON(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(document); err != nil {
		t.Fatalf("SPDX 2.3 rejected the SBOM: %v", err)
	}
	if err := schema.Validate(map[string]any{"spdxVersion": "SPDX-2.3"}); err == nil {
		t.Fatal("SPDX validator accepted a document without the required fields")
	}
}
