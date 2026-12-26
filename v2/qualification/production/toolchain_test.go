package production

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGo(t *testing.T, goTool, root string, environment []string, arguments ...string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), goTool, arguments...)
	command.Dir = root
	command.Env = environment
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
	return string(output)
}

func nonEmptyLines(value string) []string {
	var result []string
	for _, line := range strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			result = append(result, line)
		}
	}
	return result
}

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

func goTool(t *testing.T) string {
	t.Helper()
	configured := strings.TrimSpace(os.Getenv("MW_GO"))
	if configured == "" {
		var err error
		configured, err = exec.LookPath("go")
		if err != nil {
			t.Fatal("Go tool is required for the macOS qualification gate")
		}
	}
	absolute, err := filepath.Abs(configured)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

func appleSiliconEnvironment() []string {
	overrides := map[string]string{
		"CGO_ENABLED":  "0",
		"GOARCH":       "arm64",
		"GOARM64":      "v8.0",
		"GOENV":        "off",
		"GOEXPERIMENT": "",
		"GOFIPS140":    "off",
		"GOFLAGS":      "-mod=readonly -buildvcs=false",
		"GOOS":         "darwin",
		"GOTOOLCHAIN":  "local",
		"GOTELEMETRY":  "off",
		"GOWORK":       "off",
	}
	environment := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if found {
			if _, replaced := overrides[strings.ToUpper(key)]; replaced {
				continue
			}
		}
		environment = append(environment, entry)
	}
	for key, value := range overrides {
		environment = append(environment, fmt.Sprintf("%s=%s", key, value))
	}
	return environment
}

func environmentWith(environment []string, key, value string) []string {
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		name, _, found := strings.Cut(entry, "=")
		if found && strings.EqualFold(name, key) {
			continue
		}
		result = append(result, entry)
	}
	return append(result, key+"="+value)
}
