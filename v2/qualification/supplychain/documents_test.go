package supplychain

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/qualification/internal/buildpins"
)

const (
	inventorySchema                   = "mindweaver.release-inventory.v1"
	outputManifestSchema              = "mindweaver.release-documents.v1"
	fixtureRegenerationNotImplemented = "FIXTURE_REGENERATION_NOT_IMPLEMENTED"
	releaseMetadataMissing            = "RELEASE_METADATA_MISSING"
	sourceRevisionAttestationMissing  = "SOURCE_REVISION_ATTESTATION_MISSING"
	vulnerabilityEvidenceMissing      = "VULNERABILITY_EVIDENCE_MISSING"
	qualificationSourceDateEpoch      = int64(1787978021)
	qualificationRevision             = "3c7e92a1848ee7e37e579467428d99f7a7f93e6a"
	qualificationModuleTree           = "git-sha1:e267e3f0c7028b1033a4fa563fee5cc1e20a2aec"
	qualificationSourceUnion          = buildpins.SourceUnionSHA256
	qualificationVersion              = "0.0.0-qualification.3c7e92a"
	qualificationGeneratorName        = "MindWeaver supply-chain qualification"
	qualificationGeneratorVersion     = "1.0.0"
	spdxVersion                       = "SPDX-2.3"
)

type generatedDocument struct {
	Name string
	Data []byte
}

type documentManifest struct {
	Schema                string         `json:"schema"`
	InventorySHA256       string         `json:"inventorySha256"`
	Files                 []manifestFile `json:"files"`
	QualificationBlockers []string       `json:"qualificationBlockers"`
}

type manifestFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func assertDerivedSupplyChainDocuments(t *testing.T, root, moduleCache, goTool string, environment []string, artifacts []builtArtifact, prepackageBlockers []string) {
	t.Helper()
	inventory, err := assembleReleaseInventory(root, moduleCache, goTool, environment, artifacts, prepackageBlockers)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateReleaseInventory(inventory); err != nil {
		t.Fatal(err)
	}
	documents, err := renderSupplyChainDocuments(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGeneratedDocuments(inventory, documents); err != nil {
		t.Fatal(err)
	}
	for _, document := range documents {
		for _, forbidden := range []string{root, goTool} {
			if bytes.Contains(bytes.ToLower(document.Data), bytes.ToLower([]byte(forbidden))) {
				t.Fatalf("generated %s contains a host-local locator", document.Name)
			}
		}
	}
	assertCommittedDocuments(t, root, documents)
	assertOfficialSchemaValidation(t, root, environment)
}

func assertOfficialSchemaValidation(t *testing.T, root string, environment []string) {
	t.Helper()
	powerShell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Fatal("OFFICIAL_SCHEMA_VALIDATOR_UNAVAILABLE")
	}
	info, err := os.Lstat(powerShell)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("OFFICIAL_SCHEMA_VALIDATOR_UNAVAILABLE")
	}
	command := exec.CommandContext(
		t.Context(), powerShell, "-NoLogo", "-NoProfile", "-NonInteractive", "-File",
		filepath.Join(root, "qualification", "supplychain", "validate_official_schemas.ps1"),
		"-ModuleRoot", root,
	)
	command.Env = environmentWith(environment, map[string]string{"POWERSHELL_TELEMETRY_OPTOUT": "1"})
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		t.Fatal("OFFICIAL_SCHEMA_VALIDATION_FAILED")
	}
}

func assertCommittedDocuments(t *testing.T, root string, documents []generatedDocument) {
	t.Helper()
	directory := filepath.Join(root, "qualification", "supplychain", "testdata", "release-documents")
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	wantNames := make([]string, 0, len(documents))
	for _, document := range documents {
		wantNames = append(wantNames, document.Name)
		actual, err := os.ReadFile(filepath.Join(directory, document.Name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(actual, document.Data) {
			t.Fatalf("committed %s is not derived from the real dual-PE inventory", document.Name)
		}
	}
	gotNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			t.Fatalf("release document directory contains non-file %s", entry.Name())
		}
		gotNames = append(gotNames, entry.Name())
	}
	sort.Strings(wantNames)
	sort.Strings(gotNames)
	if err := validateDocumentExactSet(gotNames, wantNames); err != nil {
		t.Fatalf("release document exact set = %q, want %q", gotNames, wantNames)
	}
}

func validateDocumentExactSet(gotNames, wantNames []string) error {
	got := append([]string(nil), gotNames...)
	want := append([]string(nil), wantNames...)
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		return errors.New("release document exact set mismatch")
	}
	return nil
}

func reviewedInventory(t *testing.T, root string) releaseInventory {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(root, "qualification", "supplychain", "testdata", "release-documents", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inventory releaseInventory
	if err := strictJSON(contents, &inventory); err != nil {
		t.Fatal(err)
	}
	return inventory
}

// This portable check verifies deterministic candidate documents only. The
// Windows build, official schema validator, and release authority gates remain
// mandatory in TestPrepackageSupplyChainInputClosure.
func TestCommittedSupplyChainDocumentsMatchReviewedInventory(t *testing.T) {
	root := moduleRoot(t)
	inventory := reviewedInventory(t, root)
	documents, err := renderSupplyChainDocuments(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGeneratedDocuments(inventory, documents); err != nil {
		t.Fatal(err)
	}
	assertCommittedDocuments(t, root, documents)
}

func TestDerivedSupplyChainDocumentMutationsFailClosed(t *testing.T) {
	root := moduleRoot(t)
	directory := filepath.Join(root, "qualification", "supplychain", "testdata", "release-documents")
	read := func(name string) []byte {
		t.Helper()
		contents, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}

	t.Run("duplicate JSON name", func(t *testing.T) {
		mutant := bytes.Replace(read("inventory.json"), []byte("{\n"), []byte("{\n  \"schema\": \"external-pass\",\n"), 1)
		var inventory releaseInventory
		requireErrorContains(t, strictJSON(mutant, &inventory), "duplicate")
	})

	t.Run("h1 cannot be raw SHA256", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Evidence[0].SHA256 = inventory.Components[0].GoModuleH1
		requireErrorContains(t, validateReleaseInventory(inventory), "evidence")
	})

	t.Run("source revision is explicit", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Source.Revision = strings.Repeat("0", 40)
		requireErrorContains(t, validateReleaseInventory(inventory), "source identity")
	})

	t.Run("qualification version cannot become devel", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Version.Value = "(devel)"
		requireErrorContains(t, validateReleaseInventory(inventory), "version")
	})

	t.Run("duplicate artifact dependency", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Artifacts[0].Dependencies = append(inventory.Artifacts[0].Dependencies, inventory.Artifacts[0].Dependencies[0])
		requireErrorContains(t, validateReleaseInventory(inventory), "duplicate")
	})

	t.Run("artifact main package is contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Artifacts[0].MainPackage = modulePath + "/cmd/not-shipped"
		requireErrorContains(t, validateReleaseInventory(inventory), "main package")
	})

	t.Run("artifact hash and size are contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Artifacts[0].SHA256 = strings.Repeat("0", 64)
		inventory.Artifacts[0].Size++
		requireErrorContains(t, validateReleaseInventory(inventory), "identity")
	})

	t.Run("artifact dependency set is contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Artifacts[0].Dependencies[0] = inventory.Artifacts[1].Dependencies[1]
		sort.Strings(inventory.Artifacts[0].Dependencies)
		requireErrorContains(t, validateReleaseInventory(inventory), "dependencies")
	})

	t.Run("duplicate component dependency", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		for index := range inventory.Components {
			if len(inventory.Components[index].Dependencies) != 0 {
				inventory.Components[index].Dependencies = append(inventory.Components[index].Dependencies, inventory.Components[index].Dependencies[0])
				requireErrorContains(t, validateReleaseInventory(inventory), "duplicate")
				return
			}
		}
		t.Fatal("fixture has no component dependency to mutate")
	})

	t.Run("duplicate component evidence", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Components[0].Evidence = append(inventory.Components[0].Evidence, inventory.Components[0].Evidence[0])
		requireErrorContains(t, validateReleaseInventory(inventory), "duplicate")
	})

	t.Run("component fields are contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Components[0].Name += "/mutated"
		requireErrorContains(t, validateReleaseInventory(inventory), "committed qualification contract")
	})

	t.Run("component license is contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Components[0].LicenseExpression = "Apache-2.0"
		requireErrorContains(t, validateReleaseInventory(inventory), "committed qualification contract")
	})

	t.Run("evidence path is contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Evidence[0].Path = "module-cache/mutated/LICENSE"
		requireErrorContains(t, validateReleaseInventory(inventory), "committed qualification contract")
	})

	t.Run("evidence hash is contract exact", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		inventory.Evidence[0].SHA256 = strings.Repeat("0", 64)
		requireErrorContains(t, validateReleaseInventory(inventory), "text hash")
	})

	t.Run("unknown SPDX field", func(t *testing.T) {
		mutant := bytes.Replace(read("sbom.spdx.json"), []byte("{\n"), []byte("{\n  \"status\": \"PASS\",\n"), 1)
		var document spdxDocument
		requireErrorContains(t, strictJSON(mutant, &document), "unknown field")
	})

	t.Run("SPDX tool creator includes locked generator version", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		var document spdxDocument
		if err := strictJSON(read("sbom.spdx.json"), &document); err != nil {
			t.Fatal(err)
		}
		document.CreationInfo.Creators = []string{"Tool: MindWeaver supply-chain qualification"}
		requireErrorContains(t, validateSPDXDocument(inventory, rawSHA256(read("inventory.json")), document), "header")
	})

	t.Run("SPDX namespace changes with generator version", func(t *testing.T) {
		inventorySHA := rawSHA256(read("inventory.json"))
		current, err := spdxDocumentNamespace(inventorySHA, spdxVersion, qualificationGeneratorName, qualificationGeneratorVersion)
		if err != nil {
			t.Fatal(err)
		}
		next, err := spdxDocumentNamespace(inventorySHA, spdxVersion, qualificationGeneratorName, qualificationGeneratorVersion+".next")
		if err != nil {
			t.Fatal(err)
		}
		if current == next {
			t.Fatal("SPDX namespace did not change with generator version")
		}
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		var document spdxDocument
		if err := strictJSON(read("sbom.spdx.json"), &document); err != nil {
			t.Fatal(err)
		}
		document.DocumentNamespace = next
		requireErrorContains(t, validateSPDXDocument(inventory, inventorySHA, document), "header")
	})

	t.Run("SPDX artifact fields are derived exactly", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		var document spdxDocument
		if err := strictJSON(read("sbom.spdx.json"), &document); err != nil {
			t.Fatal(err)
		}
		artifactID := spdxID("artifact:" + inventory.Artifacts[0].Name)
		for index := range document.Packages {
			if document.Packages[index].SPDXID == artifactID {
				document.Packages[index].LicenseDeclared = "MIT"
				requireErrorContains(t, validateSPDXDocument(inventory, rawSHA256(read("inventory.json")), document), "exactly derived")
				return
			}
		}
		t.Fatal("fixture has no artifact package to mutate")
	})

	t.Run("duplicate SPDX relationship triple", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		var document spdxDocument
		if err := strictJSON(read("sbom.spdx.json"), &document); err != nil {
			t.Fatal(err)
		}
		document.Relationships = append(document.Relationships, document.Relationships[0])
		requireErrorContains(t, validateSPDXDocument(inventory, rawSHA256(read("inventory.json")), document), "duplicate")
	})

	t.Run("SPDX relationship graph is derived exactly", func(t *testing.T) {
		var inventory releaseInventory
		if err := strictJSON(read("inventory.json"), &inventory); err != nil {
			t.Fatal(err)
		}
		var document spdxDocument
		if err := strictJSON(read("sbom.spdx.json"), &document); err != nil {
			t.Fatal(err)
		}
		document.Relationships = document.Relationships[1:]
		requireErrorContains(t, validateSPDXDocument(inventory, rawSHA256(read("inventory.json")), document), "exactly derived")
	})

	t.Run("external PASS is not an accepted document", func(t *testing.T) {
		got := []string{"NOTICE.txt", "external-status-PASS.json", "inventory.json", "manifest.json", "sbom.spdx.json"}
		want := []string{"NOTICE.txt", "inventory.json", "manifest.json", "sbom.spdx.json"}
		requireErrorContains(t, validateDocumentExactSet(got, want), "exact set")
	})

	t.Run("manifest hash", func(t *testing.T) {
		var manifest documentManifest
		if err := strictJSON(read("manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		manifest.Files[0].SHA256 = strings.Repeat("0", 64)
		mutant, err := canonicalJSON(manifest)
		if err != nil {
			t.Fatal(err)
		}
		documents := []generatedDocument{
			{Name: "inventory.json", Data: read("inventory.json")},
			{Name: "sbom.spdx.json", Data: read("sbom.spdx.json")},
			{Name: "NOTICE.txt", Data: read("NOTICE.txt")},
			{Name: "manifest.json", Data: mutant},
		}
		var inventory releaseInventory
		if err := strictJSON(documents[0].Data, &inventory); err != nil {
			t.Fatal(err)
		}
		requireErrorContains(t, validateGeneratedDocuments(inventory, documents), "hash mismatch")
	})
}
