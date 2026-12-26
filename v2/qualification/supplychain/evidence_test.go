package supplychain

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func validateModuleCacheEvidence(moduleCache string, modules []moduleContract, sums map[string]string) error {
	for _, module := range modules {
		key := module.path + "@" + module.version
		if sums[key] != module.h1 {
			return fmt.Errorf("go.sum %s = %q, want %q", key, sums[key], module.h1)
		}
		for _, evidence := range module.files {
			path := filepath.Join(moduleCacheDirectory(moduleCache, module), evidence.name)
			if err := validateFile(path, evidence); err != nil {
				return fmt.Errorf("%s evidence %s: %w", key, evidence.name, err)
			}
		}
	}
	return nil
}

func validateGoRuntime(t *testing.T, goTool string, environment []string, contract runtimeContract) error {
	t.Helper()
	command := exec.CommandContext(t.Context(), goTool, "version")
	command.Env = environment
	versionBytes, err := command.Output()
	if err != nil {
		return err
	}
	wantVersion := "go version " + contract.goVersion + " darwin/arm64"
	if strings.TrimSpace(string(versionBytes)) != wantVersion {
		return fmt.Errorf("selected toolchain = %q, want %q", strings.TrimSpace(string(versionBytes)), wantVersion)
	}
	command = exec.CommandContext(t.Context(), goTool, "env", "GOROOT")
	command.Env = environment
	rootBytes, err := command.Output()
	if err != nil {
		return err
	}
	root := strings.TrimSpace(string(rootBytes))
	if root == "" || !filepath.IsAbs(root) {
		return fmt.Errorf("selected toolchain returned invalid GOROOT %q", root)
	}
	for _, evidence := range contract.files {
		if err := validateFile(filepath.Join(root, evidence.name), evidence); err != nil {
			return fmt.Errorf("Go runtime evidence %s: %w", evidence.name, err)
		}
	}
	return nil
}

func validateFile(path string, contract fileContract) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() != contract.size {
		return fmt.Errorf("not the expected bounded regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(contents)
	if hex.EncodeToString(digest[:]) != contract.sha256 {
		return fmt.Errorf("raw SHA-256 mismatch")
	}
	return nil
}

func validateContractShape(modules []moduleContract, runtime runtimeContract) error {
	seen := make(map[string]bool, len(modules))
	for _, module := range modules {
		key := module.path + "@" + module.version
		moduleFilePath := filepath.FromSlash(module.path)
		if seen[key] || module.path == "" || module.version == "" || !strings.HasPrefix(module.h1, "h1:") ||
			filepath.IsAbs(moduleFilePath) || filepath.Clean(moduleFilePath) == ".." || strings.HasPrefix(filepath.Clean(moduleFilePath), ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid or duplicate module evidence contract %q", key)
		}
		seen[key] = true
		for _, evidence := range module.files {
			if err := validateFileContractShape(evidence); err != nil {
				return fmt.Errorf("%s evidence %s: %w", key, evidence.name, err)
			}
		}
	}
	if runtime.goVersion != "go1.27.0" {
		return fmt.Errorf("runtime contract selects %q", runtime.goVersion)
	}
	for _, evidence := range runtime.files {
		if err := validateFileContractShape(evidence); err != nil {
			return fmt.Errorf("runtime evidence %s: %w", evidence.name, err)
		}
	}
	return nil
}

func validateFileContractShape(evidence fileContract) error {
	if evidence.name == "" || evidence.name != filepath.Base(evidence.name) || evidence.name == "." || evidence.name == ".." ||
		evidence.size <= 0 || evidence.kind == "" {
		return errors.New("missing name, size, or evidence kind")
	}
	if len(evidence.sha256) != sha256.Size*2 {
		return errors.New("raw evidence SHA-256 must be 64 lowercase hexadecimal characters")
	}
	decoded, err := hex.DecodeString(evidence.sha256)
	if err != nil || hex.EncodeToString(decoded) != evidence.sha256 {
		return errors.New("raw evidence SHA-256 must be 64 lowercase hexadecimal characters")
	}
	return nil
}

func assessPrepackageBlockers(root string) ([]string, error) {
	blockerSet := make(map[string]bool)
	license := filepath.Join(root, "LICENSE")
	info, err := os.Lstat(license)
	switch {
	case os.IsNotExist(err):
		blockerSet[projectLicenseMissing] = true
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0:
		return nil, errors.New("project LICENSE is not a regular non-link file")
	default:
		blockerSet[projectLicenseUnreviewed] = true
	}
	blockers := make([]string, 0, len(blockerSet))
	for blocker := range blockerSet {
		blockers = append(blockers, blocker)
	}
	sort.Strings(blockers)
	return blockers, nil
}

func readModuleSums(path string) (map[string]string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect go.sum: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 1<<20 {
		return nil, errors.New("go.sum is not a bounded regular non-link file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	result := make(map[string]string)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 3 || strings.HasSuffix(fields[1], "/go.mod") {
			continue
		}
		key := fields[0] + "@" + fields[1]
		if _, exists := result[key]; exists {
			return nil, fmt.Errorf("duplicate module sum %s", key)
		}
		result[key] = fields[2]
	}
	return result, scanner.Err()
}

func cloneModuleContracts(source []moduleContract) []moduleContract {
	result := make([]moduleContract, len(source))
	copy(result, source)
	for index := range result {
		result[index].files = append([]fileContract(nil), source[index].files...)
	}
	return result
}
