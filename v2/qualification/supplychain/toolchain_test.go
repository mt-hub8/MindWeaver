package supplychain

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func moduleRoot(t *testing.T) string {
	t.Helper()
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(working, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("resolve module root: %v", err)
	}
	return root
}

func selectedGoTool(t *testing.T) string {
	t.Helper()
	configured := strings.TrimSpace(os.Getenv("MW_GO"))
	if configured == "" {
		var err error
		configured, err = exec.LookPath("go")
		if err != nil {
			t.Fatal("Go tool is required for pre-package supply-chain qualification")
		}
	}
	absolute, err := filepath.Abs(configured)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

func moduleBuildEnvironment(t *testing.T, goTool string) ([]string, string) {
	t.Helper()
	root := t.TempDir()
	// Reuse the checksum-verified module cache so a complete local checkout
	// can run offline. Each test still builds into its own empty cache.
	cmd := exec.CommandContext(t.Context(), goTool, "env", "-json", "GOROOT", "GOMODCACHE")
	cmd.Env = environmentWith(os.Environ(), map[string]string{"GOENV": "off", "GOTOOLCHAIN": "local"})
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var paths struct{ GOROOT, GOMODCACHE string }
	if err := json.Unmarshal(output, &paths); err != nil || !filepath.IsAbs(paths.GOROOT) || !filepath.IsAbs(paths.GOMODCACHE) {
		t.Fatal("Go toolchain and module cache paths must be absolute")
	}
	buildCache := filepath.Join(root, "gocache")
	goTemp := filepath.Join(root, "gotmp")
	for _, directory := range []string{buildCache, goTemp} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	overrides := map[string]string{
		"CGO_ENABLED":  "0",
		"GOARCH":       "arm64",
		"GOARM64":      "v8.0",
		"GOENV":        "off",
		"GOEXPERIMENT": "",
		"GOFIPS140":    "off",
		"GOFLAGS":      "-mod=readonly -trimpath -buildvcs=false",
		"GOOS":         "darwin",
		"GOROOT":       paths.GOROOT,
		"GOTOOLCHAIN":  "local",
		"GOTELEMETRY":  "off",
		"GOWORK":       "off",
		"GOMODCACHE":   paths.GOMODCACHE,
		"GOCACHE":      buildCache,
		"GOTMPDIR":     goTemp,
	}
	return environmentWith(os.Environ(), overrides), paths.GOMODCACHE
}

func downloadAndVerifyModules(t *testing.T, goTool, root string, environment []string) {
	t.Helper()
	for _, arguments := range [][]string{{"mod", "download"}, {"mod", "verify"}} {
		command := exec.CommandContext(t.Context(), goTool, arguments...)
		command.Dir = root
		command.Env = environment
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go %s failed: %v bytes=%d", strings.Join(arguments, " "), err, len(output))
		}
	}
}

func environmentWith(base []string, overrides map[string]string) []string {
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, found := strings.Cut(entry, "=")
		if found {
			if _, replaced := overrides[strings.ToUpper(key)]; replaced {
				continue
			}
		}
		result = append(result, entry)
	}
	for key, value := range overrides {
		result = append(result, key+"="+value)
	}
	return result
}
