package supplychain

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/qualification/internal/buildpins"
)

func buildArtifact(t *testing.T, goTool, root, outputRoot string, environment []string, artifact artifactContract) (builtArtifact, error) {
	t.Helper()
	target, _, err := artifactTarget(artifact)
	if err != nil {
		return builtArtifact{}, err
	}
	output := filepath.Join(outputRoot, artifact.name)
	result := runBoundedProcess(
		t.Context(), prepackageBuildTimeout, maxBuildOutputBytes,
		goTool, []string{"build", "-trimpath", "-buildvcs=false", "-o", output, target}, root, environment,
	)
	if err := validateBuildProcessResult(artifact.name, result); err != nil {
		return builtArtifact{}, err
	}
	contents, err := readBoundedArtifact(output)
	if err != nil {
		return builtArtifact{}, fmt.Errorf("%s: ARTIFACT_INSPECTION_FAILED", artifact.name)
	}
	if err := buildpins.CheckMachO(bytes.NewReader(contents)); err != nil {
		return builtArtifact{}, fmt.Errorf("%s: ARTIFACT_NOT_MACOS_ARM64", artifact.name)
	}
	digestBytes := sha256.Sum256(contents)
	digest := hex.EncodeToString(digestBytes[:])
	if int64(len(contents)) != artifact.size || digest != artifact.sha256 {
		return builtArtifact{}, fmt.Errorf("%s: ARTIFACT_IDENTITY_MISMATCH", artifact.name)
	}
	information, err := buildinfo.Read(bytes.NewReader(contents))
	if err != nil {
		return builtArtifact{}, fmt.Errorf("%s: BUILDINFO_UNREADABLE", artifact.name)
	}
	if information.GoVersion != goRuntimeContract.goVersion {
		return builtArtifact{}, fmt.Errorf("%s: BUILDINFO_GO_VERSION_MISMATCH", artifact.name)
	}
	modules, err := modulesFromBuildInfo(information, artifact)
	if err != nil {
		return builtArtifact{}, fmt.Errorf("%s: BUILDINFO_CONTRACT_MISMATCH", artifact.name)
	}
	return builtArtifact{name: artifact.name, path: output, size: int64(len(contents)), sha256: digest, modules: modules}, nil
}

func modulesFromBuildInfo(information *buildinfo.BuildInfo, artifact artifactContract) ([]string, error) {
	_, stem, err := artifactTarget(artifact)
	if err != nil {
		return nil, err
	}
	wantMainPackage := modulePath + "/cmd/" + stem
	if information.Path != wantMainPackage {
		return nil, fmt.Errorf("%s main package = %q, want %q", artifact.name, information.Path, wantMainPackage)
	}
	if information.Main.Path != modulePath {
		return nil, fmt.Errorf("%s main module = %q, want %q", artifact.name, information.Main.Path, modulePath)
	}
	settings := make(map[string]string)
	for _, setting := range information.Settings {
		if strings.HasPrefix(setting.Key, "vcs") {
			return nil, fmt.Errorf("%s retained forbidden VCS build setting %s", artifact.name, setting.Key)
		}
		settings[setting.Key] = setting.Value
	}
	for key, want := range map[string]string{
		"GOOS": "darwin", "GOARCH": "arm64", "GOARM64": "v8.0", "CGO_ENABLED": "0", "-trimpath": "true",
	} {
		if settings[key] != want {
			return nil, fmt.Errorf("%s build setting %s = %q, want %q", artifact.name, key, settings[key], want)
		}
	}
	modules := make([]string, 0, len(information.Deps))
	for _, dependency := range information.Deps {
		if dependency.Replace != nil {
			return nil, fmt.Errorf("%s contains replacement for %s", artifact.name, dependency.Path)
		}
		key := dependency.Path + "@" + dependency.Version
		if dependency.Sum != moduleContractSum(key) {
			return nil, fmt.Errorf("%s buildinfo sum for %s = %q", artifact.name, key, dependency.Sum)
		}
		modules = append(modules, key)
	}
	sort.Strings(modules)
	return modules, nil
}

func artifactTarget(artifact artifactContract) (target, stem string, err error) {
	stem = artifact.name
	if stem != "mindweaver" && stem != "mindweaver-pdf" {
		return "", "", fmt.Errorf("unexpected macOS command name %q", stem)
	}
	return "./cmd/" + stem, stem, nil
}

func validBuildInfo(artifact artifactContract) *buildinfo.BuildInfo {
	_, stem, err := artifactTarget(artifact)
	if err != nil {
		panic(err)
	}
	information := &buildinfo.BuildInfo{
		GoVersion: goRuntimeContract.goVersion,
		Path:      modulePath + "/cmd/" + stem,
		Main:      debug.Module{Path: modulePath, Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: "darwin"},
			{Key: "GOARCH", Value: "arm64"},
			{Key: "GOARM64", Value: "v8.0"},
			{Key: "CGO_ENABLED", Value: "0"},
			{Key: "-trimpath", Value: "true"},
		},
	}
	for _, key := range artifact.modules {
		path, version, found := strings.Cut(key, "@")
		if !found {
			panic("invalid test artifact module " + key)
		}
		information.Deps = append(information.Deps, &debug.Module{Path: path, Version: version, Sum: moduleContractSum(key)})
	}
	return information
}
