package supplychain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type releaseInventory struct {
	Schema                string               `json:"schema"`
	Product               inventoryProduct     `json:"product"`
	Source                inventorySource      `json:"source"`
	Version               inventoryVersion     `json:"version"`
	Creation              inventoryCreation    `json:"creation"`
	Artifacts             []inventoryArtifact  `json:"artifacts"`
	Components            []inventoryComponent `json:"components"`
	Evidence              []inventoryEvidence  `json:"evidence"`
	QualificationBlockers []string             `json:"qualificationBlockers"`
}

type inventorySource struct {
	Repository                  string `json:"repository"`
	Revision                    string `json:"revision"`
	ModuleTree                  string `json:"moduleTree"`
	ProductionSourceUnionSHA256 string `json:"productionSourceUnionSha256"`
	Attestation                 string `json:"attestation"`
}

type inventoryVersion struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

type inventoryCreation struct {
	Timestamp string `json:"timestamp"`
	Source    string `json:"source"`
}

type inventoryProduct struct {
	Name       string `json:"name"`
	ModulePath string `json:"modulePath"`
}

type inventoryArtifact struct {
	Name         string   `json:"name"`
	MainPackage  string   `json:"mainPackage"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	Dependencies []string `json:"dependencies"`
}

type inventoryComponent struct {
	Ref               string   `json:"ref"`
	Kind              string   `json:"kind"`
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	GoModuleH1        string   `json:"goModuleH1,omitempty"`
	LicenseExpression string   `json:"licenseExpression"`
	Evidence          []string `json:"evidence"`
	Dependencies      []string `json:"dependencies"`
}

type inventoryEvidence struct {
	Ref           string `json:"ref"`
	Path          string `json:"path"`
	Kind          string `json:"kind"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
	SPDXCandidate string `json:"spdxCandidate,omitempty"`
	Text          string `json:"text"`
}

func assembleReleaseInventory(root, moduleCache, goTool string, environment []string, artifacts []builtArtifact, prepackageBlockers []string) (releaseInventory, error) {
	inventory := releaseInventory{
		Schema:  inventorySchema,
		Product: inventoryProduct{Name: "MindWeaver", ModulePath: modulePath},
		Source: inventorySource{
			Repository: "github.com/mt-hub8/MindWeaver", Revision: qualificationRevision,
			ModuleTree: qualificationModuleTree, ProductionSourceUnionSHA256: qualificationSourceUnion,
			Attestation: "reviewed qualification input; not independently derived from Git in standalone validation",
		},
		Version: inventoryVersion{
			Value:  qualificationVersion,
			Source: "qualification-only reviewed input; real release metadata is unavailable",
		},
		Creation: inventoryCreation{
			Timestamp: time.Unix(qualificationSourceDateEpoch, 0).UTC().Format(time.RFC3339),
			Source:    fmt.Sprintf("qualification fixture SOURCE_DATE_EPOCH=%d bound to source revision; not a release publication time", qualificationSourceDateEpoch),
		},
		QualificationBlockers: append(append([]string(nil), prepackageBlockers...),
			fixtureRegenerationNotImplemented, releaseMetadataMissing, sourceRevisionAttestationMissing, vulnerabilityEvidenceMissing),
	}
	sort.Strings(inventory.QualificationBlockers)

	evidenceByPath := make(map[string]string)
	addEvidence := func(path, absolute string, contract fileContract) (string, error) {
		if _, exists := evidenceByPath[path]; exists {
			return "", fmt.Errorf("duplicate inventory evidence path %s", path)
		}
		if err := validateFile(absolute, contract); err != nil {
			return "", err
		}
		contents, err := os.ReadFile(absolute)
		if err != nil {
			return "", err
		}
		ref := stableRef("evidence", path+"\n"+contract.sha256)
		inventory.Evidence = append(inventory.Evidence, inventoryEvidence{
			Ref: ref, Path: filepath.ToSlash(path), Kind: contract.kind, Size: int64(len(contents)),
			SHA256: contract.sha256, SPDXCandidate: contract.spdxCandidate, Text: string(contents),
		})
		evidenceByPath[path] = ref
		return ref, nil
	}

	componentByKey := make(map[string]string, len(moduleContracts))
	for _, module := range moduleContracts {
		component := inventoryComponent{
			Ref: componentRef(module.path, module.version), Kind: "go-module", Name: module.path,
			Version: module.version, GoModuleH1: module.h1, LicenseExpression: moduleLicenseExpression(module),
			Dependencies: []string{},
		}
		for _, contract := range module.files {
			relative := filepath.ToSlash(filepath.Join("module-cache", filepath.FromSlash(module.path+"@"+module.version), contract.name))
			ref, err := addEvidence(relative, filepath.Join(moduleCacheDirectory(moduleCache, module), contract.name), contract)
			if err != nil {
				return releaseInventory{}, fmt.Errorf("inventory %s: %w", relative, err)
			}
			component.Evidence = append(component.Evidence, ref)
		}
		componentByKey[module.path+"@"+module.version] = component.Ref
		inventory.Components = append(inventory.Components, component)
	}

	goRoot, err := selectedGoRoot(goTool, environment)
	if err != nil {
		return releaseInventory{}, err
	}
	runtimeComponent := inventoryComponent{
		Ref: "pkg:generic/golang@1.27.0", Kind: "runtime",
		Name: "Go runtime", Version: goRuntimeContract.goVersion, LicenseExpression: "BSD-3-Clause",
		Dependencies: []string{},
	}
	for _, contract := range goRuntimeContract.files {
		relative := filepath.ToSlash(filepath.Join("toolchain", goRuntimeContract.goVersion, contract.name))
		ref, err := addEvidence(relative, filepath.Join(goRoot, contract.name), contract)
		if err != nil {
			return releaseInventory{}, fmt.Errorf("inventory %s: %w", relative, err)
		}
		runtimeComponent.Evidence = append(runtimeComponent.Evidence, ref)
	}
	inventory.Components = append(inventory.Components, runtimeComponent)

	sqliteComponent := inventoryComponent{
		Ref: "pkg:generic/sqlite@" + sqliteUpstreamVersion, Kind: "native-upstream",
		Name: "SQLite", Version: sqliteUpstreamVersion,
		LicenseExpression: "LicenseRef-SQLite-Public-Domain", Dependencies: []string{},
	}
	for _, contract := range sqliteUpstreamFiles {
		fileContract := fileContract{
			name: contract.name, size: contract.size, sha256: contract.sha256,
			kind: "UPSTREAM_PROVENANCE",
		}
		if contract.name == "LICENSE.md" {
			fileContract.kind = "UPSTREAM_LICENSE"
			fileContract.spdxCandidate = "LicenseRef-SQLite-Public-Domain"
		}
		relative := filepath.ToSlash(filepath.Join("third_party", "sqlite", sqliteUpstreamVersion, contract.name))
		ref, err := addEvidence(relative, filepath.Join(root, filepath.FromSlash(relative)), fileContract)
		if err != nil {
			return releaseInventory{}, fmt.Errorf("inventory %s: %w", relative, err)
		}
		sqliteComponent.Evidence = append(sqliteComponent.Evidence, ref)
	}
	inventory.Components = append(inventory.Components, sqliteComponent)

	wasmRef := componentByKey["github.com/ncruces/go-sqlite3-wasm/v3@v3.2.35304"]
	for index := range inventory.Components {
		if inventory.Components[index].Ref == wasmRef {
			inventory.Components[index].Dependencies = []string{sqliteComponent.Ref}
		}
	}

	if len(artifacts) != len(artifactContracts) {
		return releaseInventory{}, fmt.Errorf("built artifact count = %d, want %d", len(artifacts), len(artifactContracts))
	}
	contractByName := make(map[string]artifactContract, len(artifactContracts))
	for _, contract := range artifactContracts {
		contractByName[contract.name] = contract
	}
	for _, artifact := range artifacts {
		contract, ok := contractByName[artifact.name]
		if !ok {
			return releaseInventory{}, fmt.Errorf("unreviewed built artifact %s", artifact.name)
		}
		_, stem, err := artifactTarget(contract)
		if err != nil {
			return releaseInventory{}, err
		}
		dependencies := []string{runtimeComponent.Ref}
		for _, module := range artifact.modules {
			ref, ok := componentByKey[module]
			if !ok {
				return releaseInventory{}, fmt.Errorf("artifact %s has no component evidence for %s", artifact.name, module)
			}
			dependencies = append(dependencies, ref)
		}
		sort.Strings(dependencies)
		inventory.Artifacts = append(inventory.Artifacts, inventoryArtifact{
			Name: artifact.name, MainPackage: modulePath + "/cmd/" + stem,
			Size: artifact.size, SHA256: artifact.sha256, Dependencies: dependencies,
		})
	}
	sort.Slice(inventory.Artifacts, func(i, j int) bool { return inventory.Artifacts[i].Name < inventory.Artifacts[j].Name })
	sort.Slice(inventory.Components, func(i, j int) bool { return inventory.Components[i].Ref < inventory.Components[j].Ref })
	sort.Slice(inventory.Evidence, func(i, j int) bool { return inventory.Evidence[i].Path < inventory.Evidence[j].Path })
	return inventory, nil
}

func selectedGoRoot(goTool string, environment []string) (string, error) {
	command := exec.Command(goTool, "env", "GOROOT")
	command.Env = environment
	output, err := command.Output()
	if err != nil {
		return "", errors.New("selected Go tool did not expose its runtime root")
	}
	root := strings.TrimSpace(string(output))
	if root == "" || !filepath.IsAbs(root) {
		return "", errors.New("selected Go tool exposed an invalid runtime root")
	}
	return filepath.Clean(root), nil
}

func componentRef(path, version string) string {
	return "pkg:golang/" + path + "@" + version
}

func stableRef(kind, value string) string {
	digest := sha256.Sum256([]byte(value))
	return kind + ":" + hex.EncodeToString(digest[:12])
}

func moduleLicenseExpression(module moduleContract) string {
	for _, evidence := range module.files {
		if evidence.kind == "LICENSE" || evidence.kind == "MODULE_AUTHORED_LICENSE" || evidence.kind == "LICENSE_NOTICE_PATENT_STATEMENT" {
			return evidence.spdxCandidate
		}
	}
	return "NOASSERTION"
}
