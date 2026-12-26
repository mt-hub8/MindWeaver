package webui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// These tests execute embedded client logic with controlled DOM/network peers.
// Node is an optional test tool, never a desktop runtime dependency.
func TestClientAsyncBehavior(t *testing.T) {
	node := os.Getenv("MW_NODE")
	if node == "" {
		var err error
		node, err = exec.LookPath("node")
		if err != nil {
			t.Skip("Node unavailable; set MW_NODE or run the .test.cjs client regressions separately")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	files, err := filepath.Glob("*.test.cjs")
	if err != nil || len(files) == 0 {
		t.Fatalf("no client regression scripts found: %v", err)
	}
	command := exec.CommandContext(ctx, node, append([]string{"--test"}, files...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("client behavior tests: %v\n%s", err, output)
	}
}
