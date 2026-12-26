package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/handoff"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

type CodexOptions struct {
	Project   string
	Directory string
}

const maxHookBytes = 1 << 20

func cleanProject(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return "", store.ErrInvalidContext
	}
	dir, err := filepath.EvalSymlinks(path)
	if err != nil || dir == filepath.Dir(dir) {
		return "", store.ErrInvalidContext
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", store.ErrInvalidContext
	}
	return dir, nil
}

// Do not apply a parent project's hooks inside another checkout, including a
// nested repository or a directory reached through a symlink outside it.
func inProject(project, cwd string) bool {
	dir, err := cleanProject(cwd)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(project, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	for dir != project {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		dir = filepath.Dir(dir)
	}
	return true
}

// Only inspect the checked-out commit. Never run Git hooks, diff drivers,
// credential helpers or commands supplied by project notes.
func projectHEAD(ctx context.Context, project string) string {
	if _, err := os.Lstat(filepath.Join(project, ".git")); err != nil {
		return ""
	}
	limited, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(limited, "/usr/bin/git", "-C", project, "rev-parse", "--verify", "HEAD")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}
	raw, err := cmd.Output()
	head := strings.TrimSpace(string(raw))
	if err != nil || (len(head) != 40 && len(head) != 64) {
		return ""
	}
	if _, err = hex.DecodeString(head); err != nil {
		return ""
	}
	return head[:12]
}

// Hooks must not stop the user's turn on a local storage or protocol error.
// The only output is Codex JSON, never paths, input, SQL or error details.
func RunCodexHook(ctx context.Context, opts CodexOptions, input io.Reader, output io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()
	out, err := runHook(ctx, opts, input)
	if err != nil {
		out = handoff.Output{Message: "MindWeaver 本次交接不可用，Codex 可以继续。请检查项目钩子和本地记忆目录。"}
	}
	return json.NewEncoder(output).Encode(out)
}

func runHook(ctx context.Context, opts CodexOptions, input io.Reader) (handoff.Output, error) {
	var e handoff.Event
	var none handoff.Output
	data, err := io.ReadAll(io.LimitReader(input, maxHookBytes+1))
	if err != nil || len(data) > maxHookBytes || !utf8.Valid(data) || rejectDuplicateJSONKeys(data) != nil ||
		rejectMisCasedKnownJSONFields(data, &e) != nil || json.Unmarshal(data, &e) != nil {
		return none, store.ErrInvalidContext
	}
	project, err := cleanProject(opts.Project)
	if err != nil {
		return none, err
	}
	if !inProject(project, e.CWD) {
		return none, nil
	}
	switch e.Name {
	case "SessionStart", "UserPromptSubmit", "Stop", "Interrupt":
	default:
		return none, nil
	}
	db, err := store.OpenContextStore(ctx, opts.Directory)
	if err != nil {
		return none, err
	}
	defer db.Close()
	return (handoff.Service{DB: db}).Handle(ctx, project, projectHEAD(ctx, project), e)
}
