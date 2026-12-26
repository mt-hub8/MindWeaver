package supplychain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/qualification/internal/buildpins"
)

const (
	modulePath               = "github.com/mt-hub8/MindWeaver/v2"
	projectLicenseMissing    = "PROJECT_LICENSE_MISSING"
	projectLicenseUnreviewed = "PROJECT_LICENSE_UNREVIEWED"
)

type artifactContract struct {
	name    string
	size    int64
	sha256  string
	modules []string
}

type builtArtifact struct {
	name    string
	path    string
	size    int64
	sha256  string
	modules []string
}

type fileContract struct {
	name          string
	size          int64
	sha256        string
	kind          string
	spdxCandidate string
}

type moduleContract struct {
	path    string
	version string
	h1      string
	files   []fileContract
}

type runtimeContract struct {
	goVersion string
	files     []fileContract
}

// This contract is a pre-package input boundary, not a release result. It
// derives the shipped module sets from real Mach-O build information and then
// keeps authority-owned inputs as explicit blockers. It never emits an SBOM,
// NOTICE, signature, installer, or release PASS artifact.

var artifactContracts = []artifactContract{
	{
		name: "mindweaver", size: buildpins.AppSize,
		sha256: buildpins.AppSHA256,
		modules: []string{
			"github.com/ncruces/go-sqlite3-wasm/v3@v3.2.35304",
			"github.com/ncruces/go-sqlite3@v0.35.3",
			"github.com/ncruces/julianday@v1.0.0",
			"golang.org/x/sys@v0.47.0",
		},
	},
	{
		name: "mindweaver-pdf", size: buildpins.PDFSize,
		sha256: buildpins.PDFSHA256,
		modules: []string{
			"github.com/mgilbir/formalis@v0.3.1",
			"github.com/mgilbir/golittlecms@v0.0.0-20260727161601-f6af7cfe1556",
			"github.com/mgilbir/gopenjpeg@v0.0.0-20260727163526-8a139bc479b2",
			"github.com/mgilbir/pdf0@v0.1.0",
		},
	},
}

var moduleContracts = []moduleContract{
	{
		path: "github.com/mgilbir/formalis", version: "v0.3.1",
		h1: "h1:NyYe/EcRYJ2jUjgaZG98lNXgJ7H+jgy6mq7HXOnQxl8=",
		files: []fileContract{
			{"LICENSE", 1082, "4e9651455e1b761ed462c50f60c4618c8985f46404e8db467def14848e77725a", "LICENSE", "MIT"},
		},
	},
	{
		path: "github.com/mgilbir/golittlecms", version: "v0.0.0-20260727161601-f6af7cfe1556",
		h1: "h1:2ZUsOgMhxpHCYC8jyzeEnJZFLYGbXhqjAJWJBvY8q4U=",
		files: []fileContract{
			{"LICENSE", 1199, "4b0b89edd67872e0507e20e03032e4dc4eb194f88082f80acee13a13fb73317c", "LICENSE", "MIT"},
		},
	},
	{
		path: "github.com/mgilbir/gopenjpeg", version: "v0.0.0-20260727163526-8a139bc479b2",
		h1: "h1:kdDIM4JNxn9gsRk5Zo6mtmcFpBqnl9gTVUwf9t6lIRk=",
		files: []fileContract{
			{"LICENSE", 2167, "958dc940b3916ca8b4d373f24027e26e29623828f41205de09e9c680e5539f78", "LICENSE_NOTICE_PATENT_STATEMENT", "BSD-2-Clause"},
		},
	},
	{
		path: "github.com/mgilbir/pdf0", version: "v0.1.0",
		h1: "h1:rfBK18bcQ4kHQTXBmriAb07TafhG2w1fLflq9lHgaG4=",
		files: []fileContract{
			{"LICENSE", 1082, "4e9651455e1b761ed462c50f60c4618c8985f46404e8db467def14848e77725a", "LICENSE", "MIT"},
		},
	},
	{
		path: "github.com/ncruces/go-sqlite3-wasm/v3", version: "v3.2.35304",
		h1: "h1:5NoQAewtgKNK3G4bjNPxVoGXu6F6NzLXWCTdD5FFAEY=",
		files: []fileContract{
			{"LICENSE", 918, "13219037ddf63dbbcf174bf59525d602df7a2e30083f63be566715c858fcb19e", "MODULE_AUTHORED_LICENSE", "MIT-0"},
			{"README.md", 435, "fb8084fccb5733ccc4af421ff026812da7852e91516bdf7c70d007eb46744383", "UPSTREAM_LICENSE_RETENTION_STATEMENT", ""},
		},
	},
	{
		path: "github.com/ncruces/go-sqlite3", version: "v0.35.3",
		h1: "h1:Ei07Zv1qfV/vyXzelhFsyS5Oh9TArBZHsmFk14Xv3GY=",
		files: []fileContract{
			{"LICENSE", 1068, "8929c89a593807bf0c042272adc7301376a661050876bd702ebdd36cd7c55d2b", "LICENSE", "MIT"},
		},
	},
	{
		path: "github.com/ncruces/julianday", version: "v1.0.0",
		h1: "h1:fH0OKwa7NWvniGQtxdJRxAgkBMolni2BjDHaWTxqt7M=",
		files: []fileContract{
			{"LICENSE", 1068, "38ae43959daf953a393a585b2988672cb65a5a541aca0d0be5e72595a0a16883", "LICENSE", "MIT"},
		},
	},
	{
		path: "golang.org/x/sys", version: "v0.47.0",
		h1: "h1:o7XGOvZQCADBQQ4Y7VNq2dRWQR7JmOUW8Kxx4ZsNgWs=",
		files: []fileContract{
			{"LICENSE", 1453, "911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad", "LICENSE", "BSD-3-Clause"},
			{"PATENTS", 1303, "96f408bfae65bf137fc2525d3ecb030271c50c1e90799f87abf8846d8dd505cc", "PATENT_GRANT", "LicenseRef-Go-Patent-Grant"},
		},
	},
}

var goRuntimeContract = runtimeContract{
	goVersion: "go1.27.0",
	files: []fileContract{
		{"LICENSE", 1453, "911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad", "LICENSE", "BSD-3-Clause"},
		{"PATENTS", 1303, "96f408bfae65bf137fc2525d3ecb030271c50c1e90799f87abf8846d8dd505cc", "PATENT_GRANT", "LicenseRef-Go-Patent-Grant"},
		{"VERSION", 35, "964a484ac6011bfc2770d672c3ba1c466f64258fcb0441c8147adb1ac2ee3b30", "TOOLCHAIN_IDENTITY", ""},
	},
}

// These tests execute the packaged commands and inspect the native toolchain.
func requireAppleSilicon(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("prepackaging requires an Apple silicon Mac")
	}
}

func TestPrepackageSupplyChainInputClosure(t *testing.T) {
	requireAppleSilicon(t)
	root := moduleRoot(t)
	goTool := selectedGoTool(t)
	environment, moduleCache := moduleBuildEnvironment(t, goTool)
	downloadAndVerifyModules(t, goTool, root, environment)
	validateSQLiteTranslationUpstreamProvenance(t, root, moduleCache)

	if err := validateContractShape(moduleContracts, goRuntimeContract); err != nil {
		t.Fatal(err)
	}
	moduleSums, err := readModuleSums(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateModuleCacheEvidence(moduleCache, moduleContracts, moduleSums); err != nil {
		t.Fatal(err)
	}
	if err := validateGoRuntime(t, goTool, environment, goRuntimeContract); err != nil {
		t.Fatal(err)
	}

	actual := make(map[string][]string, len(artifactContracts))
	builtArtifacts := make([]builtArtifact, 0, len(artifactContracts))
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	if err := os.Mkdir(artifactRoot, 0o700); err != nil {
		t.Fatal("create bounded artifact output directory")
	}
	for _, artifact := range artifactContracts {
		built, err := buildArtifact(t, goTool, root, artifactRoot, environment, artifact)
		if err != nil {
			t.Fatal(err)
		}
		builtArtifacts = append(builtArtifacts, built)
		actual[artifact.name] = built.modules
	}
	if err := validateArtifactDirectory(artifactRoot, artifactContracts); err != nil {
		t.Fatal(err)
	}
	if err := validateArtifactMapping(actual, artifactContracts, moduleContracts); err != nil {
		t.Fatal(err)
	}
	blockers, err := assessPrepackageBlockers(root)
	if err != nil {
		t.Fatal(err)
	}
	wantBlockers := []string{projectLicenseMissing}
	if !slices.Equal(blockers, wantBlockers) {
		t.Fatalf("pre-package blockers = %q, want %q", blockers, wantBlockers)
	}
	assertDerivedSupplyChainDocuments(t, root, moduleCache, goTool, environment, builtArtifacts, blockers)
}

func TestPrepackageInventoryStructuralMutationsFailClosed(t *testing.T) {
	t.Run("unknown module", func(t *testing.T) {
		mutantArtifacts := cloneArtifactContracts(artifactContracts)
		mutantArtifacts[0].modules = append(mutantArtifacts[0].modules, "example.invalid/unknown@v1.0.0")
		actual := expectedArtifactMapping(mutantArtifacts)
		requireErrorContains(t, validateArtifactMapping(actual, mutantArtifacts, moduleContracts), "unknown module")
	})

	t.Run("wrong executable mapping", func(t *testing.T) {
		actual := expectedArtifactMapping(artifactContracts)
		actual["mindweaver"][0] = "github.com/mgilbir/pdf0@v0.1.0"
		requireErrorContains(t, validateArtifactMapping(actual, artifactContracts, moduleContracts), "module mapping")
	})

	t.Run("module replacement", func(t *testing.T) {
		artifact := artifactContracts[0]
		information := validBuildInfo(artifact)
		information.Deps[0].Replace = &debug.Module{Path: "example.invalid/replacement", Version: "v1.0.1"}
		_, err := modulesFromBuildInfo(information, artifact)
		requireErrorContains(t, err, "replacement")
	})

	t.Run("wrong main package path", func(t *testing.T) {
		artifact := artifactContracts[0]
		information := validBuildInfo(artifact)
		information.Path = modulePath + "/cmd/not-mindweaver"
		_, err := modulesFromBuildInfo(information, artifact)
		requireErrorContains(t, err, "main package")
	})

	t.Run("h1 used as raw SHA-256", func(t *testing.T) {
		mutant := cloneModuleContracts(moduleContracts)
		mutant[0].files[0].sha256 = mutant[0].h1
		requireErrorContains(t, validateContractShape(mutant, goRuntimeContract), "raw evidence SHA-256")
	})
}

func requireErrorContains(t *testing.T, err error, fragment string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), fragment) {
		t.Fatalf("error = %v, want target reason containing %q", err, fragment)
	}
}

func validateArtifactMapping(actual map[string][]string, artifacts []artifactContract, modules []moduleContract) error {
	wantNames := make([]string, 0, len(artifacts))
	commandStems := make(map[string]bool, len(artifacts))
	knownModules := make(map[string]bool, len(modules))
	for _, module := range modules {
		knownModules[module.path+"@"+module.version] = true
	}
	shipped := make(map[string]bool, len(modules))
	for _, artifact := range artifacts {
		_, stem, err := artifactTarget(artifact)
		if err != nil {
			return err
		}
		if commandStems[stem] {
			return fmt.Errorf("duplicate artifact command stem %q", stem)
		}
		commandStems[stem] = true
		wantNames = append(wantNames, artifact.name)
		got, ok := actual[artifact.name]
		if !ok {
			return fmt.Errorf("missing artifact inventory %s", artifact.name)
		}
		got = append([]string(nil), got...)
		want := append([]string(nil), artifact.modules...)
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("%s module mapping = %q, want %q", artifact.name, got, want)
		}
		for _, key := range got {
			if !knownModules[key] {
				return fmt.Errorf("%s contains unknown module %s", artifact.name, key)
			}
			shipped[key] = true
		}
	}
	sort.Strings(wantNames)
	gotNames := make([]string, 0, len(actual))
	for name := range actual {
		gotNames = append(gotNames, name)
	}
	sort.Strings(gotNames)
	if !slices.Equal(gotNames, wantNames) {
		return fmt.Errorf("artifact inventory exact-set = %q, want %q", gotNames, wantNames)
	}
	if len(shipped) != len(knownModules) {
		return errors.New("legal evidence contains a module that is not linked into either executable")
	}
	return nil
}

func expectedArtifactMapping(artifacts []artifactContract) map[string][]string {
	result := make(map[string][]string, len(artifacts))
	for _, artifact := range artifacts {
		result[artifact.name] = append([]string(nil), artifact.modules...)
	}
	return result
}

func cloneArtifactContracts(source []artifactContract) []artifactContract {
	result := make([]artifactContract, len(source))
	copy(result, source)
	for index := range result {
		result[index].modules = append([]string(nil), source[index].modules...)
	}
	return result
}

func moduleContractSum(key string) string {
	for _, module := range moduleContracts {
		if module.path+"@"+module.version == key {
			return module.h1
		}
	}
	return ""
}

func moduleCacheDirectory(moduleCache string, module moduleContract) string {
	return filepath.Join(moduleCache, filepath.FromSlash(module.path+"@"+module.version))
}
