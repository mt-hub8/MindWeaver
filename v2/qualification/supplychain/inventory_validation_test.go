package supplychain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

func expectedInventoryComponents() map[string]inventoryComponent {
	expected := make(map[string]inventoryComponent, len(moduleContracts)+2)
	for _, module := range moduleContracts {
		component := inventoryComponent{
			Ref: componentRef(module.path, module.version), Kind: "go-module", Name: module.path,
			Version: module.version, GoModuleH1: module.h1, LicenseExpression: moduleLicenseExpression(module),
			Dependencies: []string{},
		}
		for _, contract := range module.files {
			path := filepath.ToSlash(filepath.Join("module-cache", filepath.FromSlash(module.path+"@"+module.version), contract.name))
			component.Evidence = append(component.Evidence, stableRef("evidence", path+"\n"+contract.sha256))
		}
		expected[component.Ref] = component
	}
	runtime := inventoryComponent{
		Ref: "pkg:generic/golang@1.27.0", Kind: "runtime", Name: "Go runtime",
		Version: goRuntimeContract.goVersion, LicenseExpression: "BSD-3-Clause", Dependencies: []string{},
	}
	for _, contract := range goRuntimeContract.files {
		path := filepath.ToSlash(filepath.Join("toolchain", goRuntimeContract.goVersion, contract.name))
		runtime.Evidence = append(runtime.Evidence, stableRef("evidence", path+"\n"+contract.sha256))
	}
	expected[runtime.Ref] = runtime

	sqlite := inventoryComponent{
		Ref: "pkg:generic/sqlite@" + sqliteUpstreamVersion, Kind: "native-upstream", Name: "SQLite",
		Version: sqliteUpstreamVersion, LicenseExpression: "LicenseRef-SQLite-Public-Domain", Dependencies: []string{},
	}
	for _, contract := range sqliteUpstreamFiles {
		path := filepath.ToSlash(filepath.Join("third_party", "sqlite", sqliteUpstreamVersion, contract.name))
		sqlite.Evidence = append(sqlite.Evidence, stableRef("evidence", path+"\n"+contract.sha256))
	}
	expected[sqlite.Ref] = sqlite

	wasmRef := componentRef("github.com/ncruces/go-sqlite3-wasm/v3", "v3.2.35304")
	wasm := expected[wasmRef]
	wasm.Dependencies = []string{sqlite.Ref}
	expected[wasmRef] = wasm
	return expected
}

func expectedInventoryEvidence() map[string]inventoryEvidence {
	expected := make(map[string]inventoryEvidence)
	add := func(path string, contract fileContract) {
		ref := stableRef("evidence", path+"\n"+contract.sha256)
		expected[ref] = inventoryEvidence{
			Ref: ref, Path: path, Kind: contract.kind, Size: contract.size,
			SHA256: contract.sha256, SPDXCandidate: contract.spdxCandidate,
		}
	}
	for _, module := range moduleContracts {
		for _, contract := range module.files {
			add(filepath.ToSlash(filepath.Join("module-cache", filepath.FromSlash(module.path+"@"+module.version), contract.name)), contract)
		}
	}
	for _, contract := range goRuntimeContract.files {
		add(filepath.ToSlash(filepath.Join("toolchain", goRuntimeContract.goVersion, contract.name)), contract)
	}
	for _, contract := range sqliteUpstreamFiles {
		file := fileContract{name: contract.name, size: contract.size, sha256: contract.sha256, kind: "UPSTREAM_PROVENANCE"}
		if contract.name == "LICENSE.md" {
			file.kind = "UPSTREAM_LICENSE"
			file.spdxCandidate = "LicenseRef-SQLite-Public-Domain"
		}
		add(filepath.ToSlash(filepath.Join("third_party", "sqlite", sqliteUpstreamVersion, contract.name)), file)
	}
	return expected
}

func validateReleaseInventory(inventory releaseInventory) error {
	if inventory.Schema != inventorySchema || inventory.Product != (inventoryProduct{Name: "MindWeaver", ModulePath: modulePath}) {
		return errors.New("inventory header does not match the frozen schema")
	}
	wantSource := inventorySource{
		Repository: "github.com/mt-hub8/MindWeaver", Revision: qualificationRevision,
		ModuleTree: qualificationModuleTree, ProductionSourceUnionSHA256: qualificationSourceUnion,
		Attestation: "reviewed qualification input; not independently derived from Git in standalone validation",
	}
	if inventory.Source != wantSource || !validRawSHA256(inventory.Source.ProductionSourceUnionSHA256) {
		return errors.New("inventory source identity is not the explicit qualification revision")
	}
	wantVersion := inventoryVersion{
		Value:  qualificationVersion,
		Source: "qualification-only reviewed input; real release metadata is unavailable",
	}
	if inventory.Version != wantVersion || inventory.Version.Value == "(devel)" {
		return errors.New("inventory version is not the explicit qualification input")
	}
	wantCreation := inventoryCreation{
		Timestamp: time.Unix(qualificationSourceDateEpoch, 0).UTC().Format(time.RFC3339),
		Source:    fmt.Sprintf("qualification fixture SOURCE_DATE_EPOCH=%d bound to source revision; not a release publication time", qualificationSourceDateEpoch),
	}
	if inventory.Creation != wantCreation {
		return errors.New("inventory creation input is not the explicit qualification fixture")
	}
	if !slices.Equal(inventory.QualificationBlockers, []string{fixtureRegenerationNotImplemented, projectLicenseMissing, releaseMetadataMissing, sourceRevisionAttestationMissing, vulnerabilityEvidenceMissing}) {
		return fmt.Errorf("inventory qualification blockers = %q", inventory.QualificationBlockers)
	}
	if len(inventory.Artifacts) != 2 || inventory.Artifacts[0].Name != "mindweaver" || inventory.Artifacts[1].Name != "mindweaver-pdf" {
		return errors.New("inventory artifact exact set is not the macOS command set")
	}
	componentRefs := make(map[string]bool, len(inventory.Components))
	evidenceRefs := make(map[string]bool, len(inventory.Evidence))
	evidencePaths := make(map[string]bool, len(inventory.Evidence))
	expectedEvidence := expectedInventoryEvidence()
	wantEvidenceCount := len(goRuntimeContract.files) + len(sqliteUpstreamFiles)
	for _, module := range moduleContracts {
		wantEvidenceCount += len(module.files)
	}
	if len(inventory.Components) != len(moduleContracts)+2 || len(inventory.Evidence) != wantEvidenceCount {
		return errors.New("inventory component or evidence exact set mismatch")
	}
	for _, evidence := range inventory.Evidence {
		localPath := filepath.Clean(filepath.FromSlash(evidence.Path))
		if evidence.Ref == "" || evidenceRefs[evidence.Ref] || evidence.Path == "" || evidencePaths[strings.ToLower(evidence.Path)] ||
			filepath.IsAbs(localPath) || localPath == ".." || strings.HasPrefix(localPath, ".."+string(filepath.Separator)) ||
			evidence.Size <= 0 || int64(len([]byte(evidence.Text))) != evidence.Size || !validRawSHA256(evidence.SHA256) {
			return fmt.Errorf("invalid inventory evidence %s", evidence.Path)
		}
		digest := sha256.Sum256([]byte(evidence.Text))
		if hex.EncodeToString(digest[:]) != evidence.SHA256 {
			return fmt.Errorf("inventory evidence %s text hash mismatch", evidence.Path)
		}
		want, ok := expectedEvidence[evidence.Ref]
		if !ok || evidence.Path != want.Path || evidence.Kind != want.Kind || evidence.Size != want.Size ||
			evidence.SHA256 != want.SHA256 || evidence.SPDXCandidate != want.SPDXCandidate {
			return fmt.Errorf("inventory evidence %s does not match its committed qualification contract", evidence.Path)
		}
		evidenceRefs[evidence.Ref] = true
		evidencePaths[strings.ToLower(evidence.Path)] = true
	}
	referencedEvidence := make(map[string]bool, len(inventory.Evidence))
	expectedComponents := expectedInventoryComponents()
	for _, component := range inventory.Components {
		if component.Ref == "" || componentRefs[component.Ref] || component.Name == "" || component.Version == "" || component.LicenseExpression == "" {
			return fmt.Errorf("invalid or duplicate inventory component %s", component.Ref)
		}
		if component.Kind == "go-module" {
			if !validGoModuleH1(component.GoModuleH1) || validRawSHA256(component.GoModuleH1) {
				return fmt.Errorf("component %s does not distinguish Go h1 from raw SHA-256", component.Ref)
			}
		} else if component.GoModuleH1 != "" {
			return fmt.Errorf("non-module component %s carries Go h1", component.Ref)
		}
		if err := rejectDuplicateStrings(component.Evidence, "component evidence"); err != nil {
			return fmt.Errorf("component %s: %w", component.Ref, err)
		}
		if err := rejectDuplicateStrings(component.Dependencies, "component dependency"); err != nil {
			return fmt.Errorf("component %s: %w", component.Ref, err)
		}
		want, ok := expectedComponents[component.Ref]
		if !ok || component.Kind != want.Kind || component.Name != want.Name || component.Version != want.Version ||
			component.GoModuleH1 != want.GoModuleH1 || component.LicenseExpression != want.LicenseExpression ||
			!slices.Equal(component.Evidence, want.Evidence) || !slices.Equal(component.Dependencies, want.Dependencies) {
			return fmt.Errorf("component %s does not match its committed qualification contract", component.Ref)
		}
		for _, ref := range component.Evidence {
			if !evidenceRefs[ref] || referencedEvidence[ref] {
				return fmt.Errorf("component %s references unknown evidence %s", component.Ref, ref)
			}
			referencedEvidence[ref] = true
		}
		componentRefs[component.Ref] = true
	}
	referencedComponents := make(map[string]bool, len(inventory.Components))
	for _, component := range inventory.Components {
		for _, dependency := range component.Dependencies {
			if !componentRefs[dependency] {
				return fmt.Errorf("component %s references unknown dependency %s", component.Ref, dependency)
			}
			referencedComponents[dependency] = true
		}
	}
	for _, artifact := range inventory.Artifacts {
		if artifact.Size <= 0 || !validRawSHA256(artifact.SHA256) || artifact.MainPackage == "" {
			return fmt.Errorf("invalid artifact %s", artifact.Name)
		}
		if err := rejectDuplicateStrings(artifact.Dependencies, "artifact dependency"); err != nil {
			return fmt.Errorf("artifact %s: %w", artifact.Name, err)
		}
		var contract *artifactContract
		for index := range artifactContracts {
			if artifactContracts[index].name == artifact.Name {
				contract = &artifactContracts[index]
				break
			}
		}
		if contract == nil {
			return fmt.Errorf("artifact %s has no committed qualification contract", artifact.Name)
		}
		_, stem, err := artifactTarget(*contract)
		if err != nil || artifact.MainPackage != modulePath+"/cmd/"+stem {
			return fmt.Errorf("artifact %s main package does not match its committed qualification contract", artifact.Name)
		}
		if artifact.Size != contract.size || artifact.SHA256 != contract.sha256 {
			return fmt.Errorf("artifact %s identity does not match its committed qualification contract", artifact.Name)
		}
		wantDependencies := []string{"pkg:generic/golang@1.27.0"}
		for _, moduleKey := range contract.modules {
			for _, module := range moduleContracts {
				if module.path+"@"+module.version == moduleKey {
					wantDependencies = append(wantDependencies, componentRef(module.path, module.version))
				}
			}
		}
		sort.Strings(wantDependencies)
		if !slices.Equal(artifact.Dependencies, wantDependencies) {
			return fmt.Errorf("artifact %s dependencies do not match its committed qualification contract", artifact.Name)
		}
		for _, dependency := range artifact.Dependencies {
			if !componentRefs[dependency] {
				return fmt.Errorf("artifact %s references unknown dependency %s", artifact.Name, dependency)
			}
			referencedComponents[dependency] = true
		}
	}
	if len(referencedComponents) != len(componentRefs) || len(referencedEvidence) != len(evidenceRefs) {
		return errors.New("inventory contains unreachable component or evidence")
	}
	return nil
}

func rejectDuplicateStrings(values []string, label string) error {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			return fmt.Errorf("duplicate or empty %s %q", label, value)
		}
		seen[value] = true
	}
	return nil
}

func validRawSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func validGoModuleH1(value string) bool {
	if !strings.HasPrefix(value, "h1:") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "h1:"))
	return err == nil && len(decoded) == sha256.Size && "h1:"+base64.StdEncoding.EncodeToString(decoded) == value
}
