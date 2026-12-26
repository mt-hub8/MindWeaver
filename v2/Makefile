GO ?= go
NODE ?= node

# Use an explicit Go binary for the contract tests, including -trimpath builds.
export GOTOOLCHAIN := local
export GOTELEMETRY := off
export GOWORK := off
export GOFLAGS := -mod=readonly -trimpath -buildvcs=false
export GOARM64 := v8.0
export GOENV := off
export GOEXPERIMENT :=
export GOFIPS140 := off
export CGO_ENABLED := 0
export MW_GO := $(shell command -v "$(GO)")
export MW_NODE ?= $(shell command -v "$(NODE)")
# macOS /var and /tmp can be symlinks. The Vault requires real paths.
export TMPDIR := $(realpath $(if $(TMPDIR),$(TMPDIR),/tmp))

.PHONY: build run package-mac test-mac-package modules test-fast test test-codex test-handoff verify verify-standalone refresh-fixtures

build: modules
	"$(GO)" build -o .build/ ./cmd/mindweaver ./cmd/mindweaver-pdf

run: build
	./.build/mindweaver serve -no-browser -context-dir "$(CURDIR)/contexts"

package-mac: modules
	sh scripts/package-mac.sh

test-mac-package: package-mac
	"$(GO)" test -count=1 -tags=packagecheck -run '^TestPackagedMacLauncher$$' ./cmd/mindweaver

modules:
	"$(GO)" mod download
	"$(GO)" mod verify

test-fast:
	"$(GO)" test ./cmd/... ./internal/... ./platform/... ./openapi/...

test: modules
	"$(GO)" test -count=1 ./...

test-codex: build
	"$(NODE)" scripts/test-codex.cjs

test-handoff: build
	"$(NODE)" scripts/test-handoff.cjs

verify:
	./scripts/ci.sh

verify-standalone:
	./scripts/verify-standalone.sh

# Recompile the second package after the first has written the new build pins.
refresh-fixtures: modules
	"$(GO)" test -count=1 -tags=refreshfixtures -run '^TestRefreshBuildPins$$' ./qualification/production
	"$(GO)" test -count=1 -tags=refreshfixtures -run '^TestRefreshSupplyChainFixtures$$' ./qualification/supplychain
