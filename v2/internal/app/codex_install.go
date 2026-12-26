package app

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
)

const hookFile = "hooks.json"
const hookMarker = " codex hook -project "

var hookEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "Interrupt"}
var errHookConfig = errors.New("invalid or conflicting project hook configuration")

func shellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// ConfigureCodex manages this installation's exact groups, not global Codex
// settings or hook trust. Keep every other handler and unknown property.
func ConfigureCodex(opts CodexOptions, action string) (string, error) {
	project, err := cleanProject(opts.Project)
	if err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(opts.Directory) || strings.IndexFunc(opts.Directory+exe, unicode.IsControl) >= 0 {
		return "", errHookConfig
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return "", err
	}
	defer root.Close()
	dir, err := root.Lstat(".codex")
	if errors.Is(err, os.ErrNotExist) {
		if action != "install" {
			return "当前项目未安装 MindWeaver 自动交接。", nil
		}
		if err = root.Mkdir(".codex", 0700); err != nil {
			return "", err
		}
	} else if err != nil || !dir.IsDir() {
		return "", errHookConfig
	}
	config, err := root.OpenRoot(".codex")
	if err != nil {
		return "", err
	}
	defer config.Close()
	raw, err := readHooks(config)
	if err != nil {
		return "", err
	}
	command := shellWord(exe) + hookMarker + shellWord(project) + " -context-dir " + shellWord(filepath.Clean(opts.Directory))
	next, n, err := editHooks(raw, command, action)
	if err != nil {
		return "", err
	}
	if action == "install" {
		if _, err = vault.PrepareLocalDirectory(opts.Directory); err != nil {
			return "", err
		}
	}
	if !bytes.Equal(raw, next) {
		if err = replaceHooks(config, raw, next); err != nil {
			return "", err
		}
	}
	if n == 0 {
		return "当前项目未安装 MindWeaver 自动交接。已有记忆保持不变。", nil
	}
	return fmt.Sprintf("当前项目已配置 %d/%d 个 MindWeaver 钩子。请在 Codex 的 /hooks 中检查首次信任状态。", n, len(hookEvents)), nil
}

func readHooks(root *os.Root) ([]byte, error) {
	fi, err := root.Lstat(hookFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > maxHookBytes {
		return nil, errHookConfig
	}
	f, err := root.Open(hookFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxHookBytes+1))
	if err != nil || len(raw) > maxHookBytes || !utf8.Valid(raw) || rejectDuplicateJSONKeys(raw) != nil {
		return nil, errHookConfig
	}
	return raw, nil
}

func editHooks(raw []byte, command, action string) ([]byte, int, error) {
	doc := object{}
	if raw != nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&doc) != nil || doc == nil {
			return nil, 0, errHookConfig
		}
	}
	hooks := object{}
	if value, exists := doc["hooks"]; exists {
		var ok bool
		if hooks, ok = value.(object); !ok {
			return nil, 0, errHookConfig
		}
	}
	count := 0
	changed := false
	for _, event := range hookEvents {
		timeout := json.Number("5")
		if event == "Interrupt" {
			timeout = json.Number("3")
		}
		own := object{"hooks": []any{object{"type": "command", "command": command, "timeout": timeout}}}
		var groups []any
		if value, exists := hooks[event]; exists {
			var ok bool
			if groups, ok = value.([]any); !ok {
				return nil, 0, errHookConfig
			}
		}
		found := -1
		for i, group := range groups {
			if reflect.DeepEqual(group, own) {
				if found != -1 {
					return nil, 0, errHookConfig
				}
				found = i
			} else if encoded, _ := json.Marshal(group); bytes.Contains(encoded, []byte(hookMarker)) {
				return nil, 0, errHookConfig
			}
		}
		switch {
		case found < 0 && action == "install":
			hooks[event] = append(groups, own)
			count++
			changed = true
		case found >= 0 && action == "uninstall":
			groups = append(groups[:found], groups[found+1:]...)
			if len(groups) == 0 {
				delete(hooks, event)
			} else {
				hooks[event] = groups
			}
			changed = true
		case found >= 0:
			count++
		}
	}
	if !changed {
		return raw, count, nil
	}
	if len(hooks) == 0 {
		delete(doc, "hooks")
	} else {
		doc["hooks"] = hooks
	}
	if len(doc) == 0 {
		return nil, 0, nil
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil || len(encoded) >= maxHookBytes || rejectDuplicateJSONKeys(encoded) != nil {
		return nil, 0, errHookConfig
	}
	return append(encoded, '\n'), count, nil
}

// Stage the new document in the same directory. Refuse to overwrite an edit
// made since the initial read. A first install uses a no-clobber hard link.
func replaceHooks(root *os.Root, before, after []byte) error {
	tmp := ".mindweaver-" + rand.Text()
	if after != nil {
		f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		defer root.Remove(tmp)
		_, err = f.Write(after)
		if err == nil {
			err = f.Sync()
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	current, err := readHooks(root)
	if err != nil || !bytes.Equal(current, before) {
		return errHookConfig
	}
	if after == nil {
		return root.Remove(hookFile)
	}
	if before == nil {
		return root.Link(tmp, hookFile)
	}
	return root.Rename(tmp, hookFile)
}
