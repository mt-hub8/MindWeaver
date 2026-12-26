package handoff

import (
	"context"
	"regexp"
	"strings"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

const (
	create    = "new"
	update    = "update"
	closeTask = "close"
	choose    = "choose"
)

var (
	resumePrefix = regexp.MustCompile(`(?i)^(?:请|帮我|麻烦你|我们|那就|please\s+)?(?:继续|接着|接上|恢复|接手|resume\b|continue\b|pick up\b)(?:做|处理|开发|之前的|上次的)?[ :：，,]*`)
	vague        = regexp.MustCompile(`(?i)^(?:(?:上回|上次|上一个|上轮|刚才|昨天|之前|最近|这个|当前|上次没完成|上次未完成)?(?:的)?(?:任务|工作|进度|项目|上下文|下一步|做|开发|没做完的|没完成的)?(?:吧|一下|做下去|往下做)?|where we left off|(?:with )?(?:the )?(?:last|previous|current) (?:task|work)|working|please)$`)
	finish       = regexp.MustCompile(`(?i)^(?:请)?(?:标记(?:这个|当前)?任务(?:为)?已完成|结束(?:这个|当前)?任务|任务已完成|完成交接|mark (?:this |the )?task (?:as )?(?:done|complete)|close (?:this |the )?task)$`)
	inspect      = regexp.MustCompile(`(?i)^(?:(?:上次|昨天|之前|现在|当前|刚刚|刚才)?(?:的)?(?:任务|工作|项目)?(?:进度(?:如何|怎么样|到哪(?:儿|里)?了)?|做到哪(?:儿|里)?了|有(?:什么|哪些)进展|怎么样了|什么进度)|where (?:did we leave off|are we)|(?:task |project )?status(?: update)?)$`)
	casual       = regexp.MustCompile(`(?i)^(?:你好(?:呀|啊|吗)?|早上好|晚上好|你是谁|在吗|谢谢.*|辛苦了?|好[的吧呀]?|行|可以|嗯+|对|没问题|了解了?|知道了|收到|明白了?|ok(?:ay)?|thanks.*|thank you.*|hi|hello|good (?:morning|night)|yes|no|/.*)$`)
)

type intent struct {
	goal, hint                       string
	resume, newTask, finish, inspect bool
}

func parsePrompt(prompt string) intent {
	parts := lines(prompt)
	if len(parts) == 0 {
		return intent{}
	}
	first := strings.TrimSpace(strings.TrimRight(parts[0], "。！!?？."))
	if first == "" || casual.MatchString(first) {
		return intent{}
	}
	if goal, ok := label(first, "新任务", "开新任务", "new task"); ok {
		return intent{goal: clip(goal, 240), newTask: true}
	}
	if inspect.MatchString(first) {
		return intent{resume: true, inspect: true}
	}
	if finish.MatchString(first) {
		return intent{resume: true, finish: true}
	}
	if prefix := resumePrefix.FindString(first); prefix != "" {
		hint := strings.TrimSpace(first[len(prefix):])
		if i := strings.IndexAny(hint, "，,。"); i >= 0 {
			hint = strings.TrimSpace(hint[:i])
		}
		if vague.MatchString(hint) {
			hint = ""
		}
		return intent{resume: true, hint: clip(hint, store.MaxContextName)}
	}
	return intent{goal: clip(first, 240)}
}

func (s Service) plan(ctx context.Context, prev store.CodexTurn, in intent, turn string) (store.CodexTurn, Result, error) {
	next := store.CodexTurn{Session: prev.Session, Turn: turn, Revision: prev.Revision}
	empty := Result{Project: s.DB.Project}
	if !in.resume && in.goal == "" {
		return next, empty, nil
	}
	var result Result
	var err error
	switch {
	case in.newTask:
		// A duplicate title is a create conflict, never an implicit update.
	case in.resume && in.hint != "":
		result, err = s.selectTask(ctx, in.hint, 0)
	case prev.Mode == create && in.resume && !in.inspect && !in.finish:
		next.Mode, next.Goal = create, prev.Goal
		return next, empty, nil
	case prev.Mode == choose && !in.resume:
		result, err = s.selectTask(ctx, in.goal, 0)
		if err == nil && result.Task == nil && len(result.Choices) == 0 {
			result, err = s.selectTask(ctx, "", 0)
			if result.Task != nil {
				result.Choices = []Choice{{result.Task.Name, status(result.Task.Text)}}
				result.Task = nil
				result.Rules = nil
			}
		}
	case prev.Revision > 0:
		result, err = s.selectTask(ctx, "", prev.Revision)
	case in.resume:
		result, err = s.selectTask(ctx, "", 0)
	default:
		// Without a resume cue, a partial title is not enough to bind a new session.
		result, err = s.selectTask(ctx, in.goal, 0)
		if result.Task == nil || !strings.EqualFold(title(result.Task.Name), title(in.goal)) {
			result = empty
		}
	}
	if err != nil {
		return next, empty, err
	}
	switch {
	case result.Task != nil:
		next.Revision = result.Task.Revision
		if !in.inspect && editable(*result.Task) {
			next.Mode = update
			if in.finish {
				next.Mode = closeTask
			}
		}
	case len(result.Choices) > 0:
		next.Mode, next.Revision = choose, 0
	case in.resume:
		next.Revision = 0
	case in.newTask || prev.Revision == 0:
		next.Mode, next.Goal, next.Revision = create, in.goal, 0
	default:
		// A prior revision disappeared or was completed. Do not recreate it.
		next.Revision = 0
	}
	return next, result, nil
}

func editable(task store.Entry) bool {
	return task.Origin == "codex" && strings.HasPrefix(task.Name, "交接/") && field(task.Text, "目标") != ""
}
