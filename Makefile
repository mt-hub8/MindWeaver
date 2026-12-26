# Keep the Go module independently buildable from v2/.
targets := build test-fast test test-codex verify verify-standalone refresh-fixtures

.PHONY: $(targets)
$(targets):
	$(MAKE) -C v2 $@
