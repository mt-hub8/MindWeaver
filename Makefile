# Keep the Go module independently buildable from v2/.
targets := build run package-mac test-mac-package test-fast test test-codex test-handoff verify verify-standalone refresh-fixtures

.PHONY: $(targets)
$(targets):
	$(MAKE) -C v2 $@
