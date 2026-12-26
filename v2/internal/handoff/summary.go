package handoff

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

// These checks reduce accidental capture. They cannot recognize every secret.
// Inspect the whole turn, even material that will be dropped by the formatter.
var (
	nextPhrase = regexp.MustCompile(`(?:^|[。，；！!?] *)((?:下一步|接下来)(?:是|要|需要|建议|可以|先)?[ ：:，,]*)(.+)$`)
	// Common command output and diff fragments do not make useful goals.
	logLine      = regexp.MustCompile(`(?i)^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}[T ]|(?:TRACE|DEBUG|INFO|WARN|ERROR|FATAL)[: ]|(?:go (?:test|build|run|mod|vet) |npm (?:run|install|test) |git (?:commit|push|log|status|add|diff|fetch)\b|curl |export |env )|(?:\+\+\+ |--- |@@ |diff --git )|[A-Z][A-Z0-9_]{2,}=|at [^ ]+\s*\()`)
	sensitive    = regexp.MustCompile(`(?i)(?:--(?:api[-_]?key|token|password|secret)\s+|(?:密码|口令|验证码|私钥|密钥|令牌)(?:是|为|[：:=])\s*|[a-z0-9_-]{32,}\.[a-z0-9_-]{20,}\.|[a-z0-9+/=_-]{80,})`)
	secret       = regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY|(?:bearer|basic)\s+[a-z0-9/+=._-]{6,}|(?:api[-_ ]?key|password|passwd|secret|token|authorization|cookie|密钥|密码|令牌)["']?\s*[:=：]\s*\S|\b(?:sk-|gh[pousr]_|github_pat_|xox[baprs]-)[a-z0-9_-]{8,}|AKIA[A-Z0-9]{16}|[a-z][a-z0-9+.-]*://[^/\s]+:[^/\s]+@|[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}|eyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+`)
	optOut       = regexp.MustCompile(`(?i)本轮不记|不要(?:记录|保存|记住|交接|写入记忆)|不(?:记录|保存)这(?:次|轮)|do not (?:save|remember|record)|don't (?:save|remember|record)|\bno[- ]handoff\b`)
	markdownLink = regexp.MustCompile(`!?\[([^\]\n]{1,160})\]\([^\n)]*\)`)
	location     = regexp.MustCompile(`(?:https?://|file://|/(?:Users|home|private|tmp)/|~/)[^\s<>）。，；]+`)
)

func skip(text string) bool {
	return optOut.MatchString(text) || secret.MatchString(text) || sensitive.MatchString(text)
}

func clip(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n-1]) + "…"
}

func clean(line string) string {
	line = markdownLink.ReplaceAllString(line, "$1")
	line = location.ReplaceAllString(line, "[路径]")
	line = strings.NewReplacer("**", "", "__", "", "\x60", "").Replace(line)
	line = strings.TrimLeft(line, " \t#>*-•")
	return strings.Join(strings.FieldsFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
}

// Keep short natural-language lines only. Ignore fenced code, logs, tables,
// quoted arguments and framework markup instead of replaying entire messages.
func lines(text string) []string {
	var out []string
	fenced := false
	for line := range strings.SplitSeq(text, "\n") {
		code := strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "\x60\x60\x60") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || code || line == "" || strings.ContainsRune("|{<$>", rune(line[0])) ||
			logLine.MatchString(line) {
			continue
		}
		line = clean(line)
		if line == "" || strings.HasPrefix(line, "[") {
			continue
		}
		out = append(out, line)
		if len(out) == 24 {
			break
		}
	}
	return out
}

func label(line string, names ...string) (string, bool) {
	line = strings.TrimSpace(line)
	for _, name := range names {
		if len(line) <= len(name) || !strings.EqualFold(line[:len(name)], name) {
			continue
		}
		tail := line[len(name):]
		rest := strings.TrimLeft(tail, " \t　:：-")
		if rest != tail && rest != "" {
			return rest, true
		}
	}
	return "", false
}

func field(text, key string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if v, ok := label(line, key); ok {
			return v
		}
	}
	return ""
}

type summary struct{ status, progress, evidence, open, next string }

func summarize(text string) summary {
	out := summary{status: active}
	var plain []string
	explicit := false
	for _, line := range lines(text) {
		if m := nextPhrase.FindStringSubmatchIndex(line); m != nil {
			out.next = clip(line[m[4]:m[5]], 220)
			line = strings.TrimSpace(line[:m[2]])
			if line == "" {
				continue
			}
		}
		if _, ok := label(line, "状态", "status"); ok {
			out.status = status(line)
			explicit = true
		} else if v, ok := label(line, "下一步", "接下来", "next step", "next steps", "next"); ok {
			out.next = clip(v, 220)
		} else if v, ok := label(line, "证据", "依据", "验证", "测试", "tests", "verification", "evidence"); ok {
			out.evidence = clip(v, 240)
		} else if v, ok := label(line, "未决", "未完成", "待确认", "阻塞", "待办", "blocked", "blocker", "open"); ok {
			out.open = clip(v, 200)
		} else if v, ok := label(line, "进展", "进度", "已完成", "本轮", "progress", "completed"); ok {
			out.progress = clip(v, 360)
		} else if len(plain) < 3 {
			plain = append(plain, clip(line, 220))
		}
	}
	if out.progress == "" {
		out.progress = clip(strings.Join(plain, " "), 360)
	}
	if !explicit {
		switch {
		case out.open != "" || strings.Contains(out.progress, "被阻塞") || strings.Contains(out.progress, "等待确认"):
			out.status = blocked
		case out.next == "" && (strings.HasPrefix(out.progress, "任务已完成") || strings.HasPrefix(out.progress, "全部完成") || strings.HasPrefix(strings.ToLower(out.progress), "task completed")):
			out.status = done
		}
	}
	return out
}

// buildEntry only replaces a checkpoint we generated. A note edited into a
// different format by a person remains available for read-only restoration.
func buildEntry(cur store.CodexTurn, prior *store.Entry, result summary, head string) store.Entry {
	goal := cur.Goal
	entry := store.Entry{Name: "交接/" + clip(goal, 60), Origin: "codex", Kind: "handoff"}
	var previous string
	if prior != nil {
		entry.Name, entry.Pinned = prior.Name, prior.Pinned
		goal = field(prior.Text, "目标")
		previous = field(prior.Text, "进展")
		if result.progress == "" {
			result.progress = previous
		}
		if result.progress == previous || result.status == done {
			previous = ""
		}
		if result.next == "" && result.status == active && result.progress == field(prior.Text, "进展") {
			result.next = field(prior.Text, "下一步")
		}
	}
	if result.status == done {
		result.next = ""
	}
	if result.next == "" && result.status != done {
		result.next = "对照目标检查当前工作树，确认尚未完成的部分。"
	}
	var parts []string
	for _, pair := range [][2]string{
		{"状态", result.status}, {"目标", clip(goal, 240)}, {"上轮进展", clip(previous, 220)}, {"进展", result.progress}, {"依据", result.evidence},
		{"未决", result.open}, {"下一步", result.next}, {"版本", head},
	} {
		if pair[1] != "" {
			parts = append(parts, pair[0]+" "+pair[1])
		}
	}
	entry.Text = strings.Join(parts, "\n")
	return entry
}
