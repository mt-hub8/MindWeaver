GO ?= go
NODE ?= node

# Use an explicit Go binary for the contract tests, including -trimpath builds.
export GOTOOLCHAIN := local
export GOTELEMETRY := off
export GOWORK := off
export GOFLAGS := -mod=readonly -trimpath -buildvcs=false
export GOAMD64 := v1
export GOEXPERIMENT :=
export GOFIPS140 := off
export CGO_ENABLED := 0
export MW_GO := $(shell command -v "$(GO)")
export MW_NODE ?= $(shell command -v "$(NODE)")
# macOS /var and /tmp can be symlinks. The Vault requires real paths.
export TMPDIR := $(realpath $(if $(TMPDIR),$(TMPDIR),/tmp))

.PHONY: build modules test-fast test test-codex verify verify-standalone

build: modules
	"$(GO)" build -o .build/ ./cmd/mindweaver ./cmd/mindweaver-pdf

modules:
	"$(GO)" mod download
	"$(GO)" mod verify

test-fast:
	"$(GO)" test ./cmd/... ./internal/... ./platform/... ./openapi/...

test: modules
	"$(GO)" test -count=1 ./...

test-codex: build
	"$(NODE)" scripts/test-codex.cjs

verify:
	./scripts/ci.sh

verify-standalone:
	./scripts/verify-standalone.sh
