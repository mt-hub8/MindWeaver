package production

import (
	"bufio"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/qualification/internal/buildpins"
)

const modulePath = "github.com/mt-hub8/MindWeaver/v2"

type artifactContract struct {
	name              string
	target            string
	firstParty        []string
	requiredPackages  []string
	forbiddenPackages []string
	requiredSymbols   []string
	forbiddenSymbols  []string
	modules           []string
	sourceSHA256      string
	artifactSHA256    string
}

var shippedArtifacts = []artifactContract{
	{
		name:   "mindweaver",
		target: "./cmd/mindweaver",
		firstParty: []string{
			modulePath + "/cmd/mindweaver",
			modulePath + "/internal/app",
			modulePath + "/internal/assistant",
			modulePath + "/internal/backup",
			modulePath + "/internal/blob",
			modulePath + "/internal/contexts",
			modulePath + "/internal/handoff",
			modulePath + "/internal/ingest",
			modulePath + "/internal/lifecycle",
			modulePath + "/internal/localhttp",
			modulePath + "/internal/ollama",
			modulePath + "/internal/openaicompat",
			modulePath + "/internal/pdfextract/client",
			modulePath + "/internal/pdfextract/protocol",
			modulePath + "/internal/rag",
			modulePath + "/internal/store/sqlite",
			modulePath + "/internal/transport",
			modulePath + "/internal/vault",
			modulePath + "/internal/webui",
			modulePath + "/internal/workbench",
			modulePath + "/platform",
			modulePath + "/platform/apperror",
			modulePath + "/platform/config",
			modulePath + "/platform/version",
		},
		requiredPackages: []string{
			modulePath + "/internal/app",
			modulePath + "/internal/backup",
			modulePath + "/internal/pdfextract/client",
			modulePath + "/internal/pdfextract/protocol",
		},
		forbiddenPackages: []string{
			modulePath + "/internal/pdfextract/parser",
			"github.com/mgilbir/formalis",
			"github.com/mgilbir/golittlecms",
			"github.com/mgilbir/gopenjpeg",
			"github.com/mgilbir/pdf0",
		},
		requiredSymbols: []string{
			modulePath + "/internal/backup.(*Coordinator).Create",
		},
		forbiddenSymbols: []string{
			modulePath + "/internal/pdfextract/parser.",
			"github.com/mgilbir/pdf0.",
		},
		modules: []string{
			"github.com/ncruces/go-sqlite3-wasm/v3@v3.2.35304",
			"github.com/ncruces/go-sqlite3@v0.35.3",
			"github.com/ncruces/julianday@v1.0.0",
			"golang.org/x/sys@v0.47.0",
		},
		sourceSHA256:   buildpins.AppSourceSHA256,
		artifactSHA256: buildpins.AppSHA256,
	},
	{
		name:   "mindweaver-pdf",
		target: "./cmd/mindweaver-pdf",
		firstParty: []string{
			modulePath + "/cmd/mindweaver-pdf",
			modulePath + "/internal/pdfextract/parser",
			modulePath + "/internal/pdfextract/protocol",
		},
		requiredPackages: []string{
			modulePath + "/internal/pdfextract/parser",
			modulePath + "/internal/pdfextract/protocol",
			"github.com/mgilbir/pdf0",
		},
		forbiddenPackages: []string{
			modulePath + "/internal/app",
			modulePath + "/internal/backup",
			modulePath + "/internal/pdfextract/client",
			"os/exec",
			"golang.org/x/sys/windows",
		},
		requiredSymbols: []string{
			modulePath + "/internal/pdfextract/parser.Run",
			"github.com/mgilbir/pdf0.(*Document).ExtractTextContext",
		},
		forbiddenSymbols: []string{
			modulePath + "/internal/app.",
			modulePath + "/internal/backup.",
			modulePath + "/internal/pdfextract/client.",
		},
		modules: []string{
			"github.com/mgilbir/formalis@v0.3.1",
			"github.com/mgilbir/golittlecms@v0.0.0-20260727161601-f6af7cfe1556",
			"github.com/mgilbir/gopenjpeg@v0.0.0-20260727163526-8a139bc479b2",
			"github.com/mgilbir/pdf0@v0.1.0",
		},
		sourceSHA256:   buildpins.PDFSourceSHA256,
		artifactSHA256: buildpins.PDFSHA256,
	},
}

var productionModuleSums = map[string]string{
	"github.com/mgilbir/formalis@v0.3.1":                                "h1:NyYe/EcRYJ2jUjgaZG98lNXgJ7H+jgy6mq7HXOnQxl8=",
	"github.com/mgilbir/golittlecms@v0.0.0-20260727161601-f6af7cfe1556": "h1:2ZUsOgMhxpHCYC8jyzeEnJZFLYGbXhqjAJWJBvY8q4U=",
	"github.com/mgilbir/gopenjpeg@v0.0.0-20260727163526-8a139bc479b2":   "h1:kdDIM4JNxn9gsRk5Zo6mtmcFpBqnl9gTVUwf9t6lIRk=",
	"github.com/mgilbir/pdf0@v0.1.0":                                    "h1:rfBK18bcQ4kHQTXBmriAb07TafhG2w1fLflq9lHgaG4=",
	"github.com/ncruces/go-sqlite3-wasm/v3@v3.2.35304":                  "h1:5NoQAewtgKNK3G4bjNPxVoGXu6F6NzLXWCTdD5FFAEY=",
	"github.com/ncruces/go-sqlite3@v0.35.3":                             "h1:Ei07Zv1qfV/vyXzelhFsyS5Oh9TArBZHsmFk14Xv3GY=",
	"github.com/ncruces/julianday@v1.0.0":                               "h1:fH0OKwa7NWvniGQtxdJRxAgkBMolni2BjDHaWTxqt7M=",
	"golang.org/x/sys@v0.47.0":                                          "h1:o7XGOvZQCADBQQ4Y7VNq2dRWQR7JmOUW8Kxx4ZsNgWs=",
}

// Check both Mach-O files and their linked symbols against two independent
// builds. Source imports alone cannot establish which modules were linked.
func TestMacOSCommandBuilds(t *testing.T) {
	root := moduleRoot(t)
	goTool := goTool(t)
	environment := appleSiliconEnvironment()

	wantCommands := make([]string, 0, len(shippedArtifacts))
	for _, artifact := range shippedArtifacts {
		wantCommands = append(wantCommands, modulePath+"/"+strings.TrimPrefix(artifact.target, "./"))
	}
	sort.Strings(wantCommands)
	gotCommands := commandMainPackages(t, goTool, root, environment)
	if strings.Join(gotCommands, "\n") != strings.Join(wantCommands, "\n") {
		t.Fatalf("shipped command exact-set:\n got %q\nwant %q", gotCommands, wantCommands)
	}
	for _, forbidden := range []string{"mindweaver-migrate", "mindweaver-neutral-export"} {
		for _, command := range gotCommands {
			if strings.Contains(command, forbidden) {
				t.Fatalf("legacy command %q remains in shipped exact-set", command)
			}
		}
		if _, err := os.Lstat(filepath.Join(root, "cmd", forbidden)); !os.IsNotExist(err) {
			t.Fatalf("legacy command path cmd/%s exists: %v", forbidden, err)
		}
	}

	output := t.TempDir()
	reproduction := t.TempDir()
	cacheRoot := t.TempDir()
	sources := make(map[string][]sourceEntry, len(shippedArtifacts))
	manifests := make(map[string]string, len(shippedArtifacts))
	for _, artifact := range shippedArtifacts {
		artifact := artifact
		t.Run(artifact.name, func(t *testing.T) {
			graph := packageGraph(t, goTool, root, environment, artifact.target)
			assertGraph(t, artifact, graph)
			entries, digest := commandSourceManifest(t, goTool, root, environment, artifact)
			if digest != artifact.sourceSHA256 {
				t.Errorf("source manifest SHA-256 = %s, want %s", digest, artifact.sourceSHA256)
			}
			sources[artifact.name] = entries
			manifests[artifact.name] = digest
			t.Logf("%s source files=%d sha256=%s", artifact.name, len(entries), digest)

			path := filepath.Join(output, artifact.name)
			firstEnvironment := environmentWith(environment, "GOCACHE", filepath.Join(cacheRoot, artifact.name+"-first"))
			artifactDigest := buildCheckedExecutable(t, goTool, root, firstEnvironment, artifact, path)
			if artifactDigest != artifact.artifactSHA256 {
				t.Errorf("artifact SHA-256 = %s, want %s", artifactDigest, artifact.artifactSHA256)
			}

			reproductionPath := filepath.Join(reproduction, artifact.name)
			secondEnvironment := environmentWith(environment, "GOCACHE", filepath.Join(cacheRoot, artifact.name+"-second"))
			runGo(t, goTool, root, secondEnvironment, "build", "-trimpath", "-buildvcs=false", "-o", reproductionPath, artifact.target)
			reproductionDigest := fileSHA256(t, reproductionPath)
			if reproductionDigest != artifactDigest {
				t.Errorf("two clean builds differ: first %s, second %s", artifactDigest, reproductionDigest)
			}
			t.Logf("%s sha256=%s clean-builds=2", artifact.name, artifactDigest)
		})
	}

	entries, err := os.ReadDir(output)
	if err != nil {
		t.Fatal(err)
	}
	gotArtifacts := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("artifact directory contains unexpected subdirectory %q", entry.Name())
		}
		gotArtifacts = append(gotArtifacts, entry.Name())
	}
	sort.Strings(gotArtifacts)
	wantArtifacts := []string{"mindweaver", "mindweaver-pdf"}
	if strings.Join(gotArtifacts, "\n") != strings.Join(wantArtifacts, "\n") {
		t.Fatalf("built artifact exact-set:\n got %q\nwant %q", gotArtifacts, wantArtifacts)
	}
	unionDigest, unionFiles := sourceUnionDigest(t, sources, manifests)
	if unionDigest != buildpins.SourceUnionSHA256 {
		t.Errorf("macOS source union SHA-256 = %s, want %s", unionDigest, buildpins.SourceUnionSHA256)
	}
	t.Logf("macOS source union files=%d sha256=%s", unionFiles, unionDigest)
}

func buildCheckedExecutable(t *testing.T, goTool, root string, environment []string, artifact artifactContract, path string) string {
	t.Helper()
	runGo(t, goTool, root, environment, "build", "-trimpath", "-buildvcs=false", "-o", path, artifact.target)
	if err := buildpins.CheckExecutable(path); err != nil {
		t.Fatal(err)
	}
	information, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatalf("read buildinfo: %v", err)
	}
	if information.GoVersion != "go1.27.0" {
		t.Fatalf("unexpected Go toolchain %s", information.GoVersion)
	}
	assertBuildInfo(t, artifact, information)
	assertSymbols(t, goTool, environment, path, artifact.requiredSymbols, artifact.forbiddenSymbols)
	return fileSHA256(t, path)
}

func commandMainPackages(t *testing.T, goTool, root string, environment []string) []string {
	t.Helper()
	output := runGo(t, goTool, root, environment, "list", "-f={{if eq .Name \"main\"}}{{.ImportPath}}{{end}}", "./cmd/...")
	commands := nonEmptyLines(output)
	sort.Strings(commands)
	return commands
}

func packageGraph(t *testing.T, goTool, root string, environment []string, target string) map[string]bool {
	t.Helper()
	output := runGo(t, goTool, root, environment, "list", "-deps", "-f={{.ImportPath}}", target)
	graph := make(map[string]bool)
	for _, imported := range nonEmptyLines(output) {
		graph[imported] = true
	}
	return graph
}

func assertGraph(t *testing.T, artifact artifactContract, graph map[string]bool) {
	t.Helper()
	for _, imported := range artifact.requiredPackages {
		if !graph[imported] {
			t.Errorf("%s package graph is missing %s", artifact.name, imported)
		}
	}
	for _, imported := range artifact.forbiddenPackages {
		if graph[imported] {
			t.Errorf("%s package graph contains forbidden %s", artifact.name, imported)
		}
	}

	var gotFirstParty []string
	for imported := range graph {
		if imported == modulePath || strings.HasPrefix(imported, modulePath+"/") {
			gotFirstParty = append(gotFirstParty, imported)
			assertNoLaterSegment(t, artifact.name, imported)
		}
	}
	sort.Strings(gotFirstParty)
	wantFirstParty := append([]string(nil), artifact.firstParty...)
	sort.Strings(wantFirstParty)
	if strings.Join(gotFirstParty, "\n") != strings.Join(wantFirstParty, "\n") {
		t.Errorf("%s first-party package exact-set:\n got %q\nwant %q", artifact.name, gotFirstParty, wantFirstParty)
	}
}

func assertNoLaterSegment(t *testing.T, artifactName, imported string) {
	t.Helper()
	forbidden := map[string]bool{
		"agent": true, "agents": true, "batch": true, "batches": true,
		"embedding": true, "embeddings": true, "evaluation": true, "evaluations": true,
		"kbhealth": true, "memories": true, "memory": true, "notification": true,
		"notifications": true, "reindex": true, "reindexing": true, "rerank": true,
		"reranker": true, "vector": true, "vectors": true,
	}
	relative := strings.TrimPrefix(strings.TrimPrefix(imported, modulePath), "/")
	for _, segment := range strings.Split(relative, "/") {
		if forbidden[strings.ToLower(segment)] {
			t.Errorf("%s reaches forbidden LATER package %s", artifactName, imported)
		}
	}
}

func assertBuildInfo(t *testing.T, artifact artifactContract, information *buildinfo.BuildInfo) {
	t.Helper()
	if information.Main.Path != modulePath {
		t.Errorf("main module = %q, want %q", information.Main.Path, modulePath)
	}
	settings := make(map[string]string)
	for _, setting := range information.Settings {
		settings[setting.Key] = setting.Value
		if strings.HasPrefix(setting.Key, "vcs") {
			t.Errorf("buildinfo contains forbidden VCS setting %q", setting.Key)
		}
	}
	for key, want := range map[string]string{
		"GOOS": "darwin", "GOARCH": "arm64", "GOARM64": "v8.0", "CGO_ENABLED": "0", "-trimpath": "true",
	} {
		if settings[key] != want {
			t.Errorf("build setting %s = %q, want %q", key, settings[key], want)
		}
	}
	gotModules := make([]string, 0, len(information.Deps))
	for _, dependency := range information.Deps {
		if dependency.Replace != nil {
			t.Fatalf("module replacement retained for %s", dependency.Path)
		}
		lowerPath := strings.ToLower(dependency.Path)
		for _, forbidden := range []string{"mysql", "mariadb", "flyway", "springframework"} {
			if strings.Contains(lowerPath, forbidden) {
				t.Errorf("legacy Java/MySQL dependency %s retained in %s", dependency.Path, artifact.name)
			}
		}
		key := dependency.Path + "@" + dependency.Version
		if dependency.Sum != productionModuleSums[key] {
			t.Fatalf("module sum for %s = %q", key, dependency.Sum)
		}
		gotModules = append(gotModules, key)
	}
	sort.Strings(gotModules)
	wantModules := append([]string(nil), artifact.modules...)
	sort.Strings(wantModules)
	if strings.Join(gotModules, "\n") != strings.Join(wantModules, "\n") {
		t.Errorf("module closure:\n got %q\nwant %q", gotModules, wantModules)
	}
}

func assertSymbols(t *testing.T, goTool string, environment []string, filename string, required, forbidden []string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), goTool, "tool", "nm", filename)
	command.Env = environment
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics strings.Builder
	command.Stderr = &diagnostics
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	found := make(map[string]bool, len(required))
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		for _, symbol := range required {
			if strings.Contains(line, symbol) {
				found[symbol] = true
			}
		}
		for _, symbol := range forbidden {
			if strings.Contains(line, symbol) {
				t.Errorf("Mach-O contains forbidden symbol namespace %q", symbol)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("go tool nm: %v: %s", err, diagnostics.String())
	}
	for _, symbol := range required {
		if !found[symbol] {
			t.Errorf("Mach-O is missing required linked symbol %q", symbol)
		}
	}
}

func fileSHA256(t *testing.T, filename string) string {
	t.Helper()
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}
