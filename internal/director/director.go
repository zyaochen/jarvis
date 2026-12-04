// Package director runs the director headless on one task: the same CLAUDE.md
// flow as an interactive session, for work nobody is watching (schedules,
// `jarvis dispatch`, evals).
package director

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

// Opts tune one headless director run.
type Opts struct {
	Preset  string
	Lean    bool
	Timeout time.Duration
	Why     string // who started it, e.g. "定时任务 weekly-report"; goes into the prompt
	Extra   string // more context for the director (check output, ...)
	Record  bool   // record the run in the task ledger (evals sum it themselves)
	Env     []string
}

// Run hands task t to a fresh director session and waits for it.
func Run(ctx context.Context, cfg home.Config, t *task.Task, o Opts) (runner.Result, error) {
	name := "0-director"
	n := 0
	if o.Record {
		var err error
		if t, n, err = task.ReserveRun(t.ID); err != nil {
			return runner.Result{}, err
		}
		name = fmt.Sprintf("%d-director", n)
	}
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: o.Preset, Effort: "high", Role: "director", Prompt: Prompt(t, o), Lean: o.Lean,
		Cwd: home.Dir(), PermissionMode: "dontAsk", Timeout: o.Timeout, Env: o.Env,
		OutDir: filepath.Join(t.Dir, "runs"), Name: name,
	})
	if err != nil || !o.Record {
		return res, err
	}
	return res, task.AddRun(t.ID, runner.Record(n, res))
}

// Prompt is the opening message of a headless director: nobody can answer
// questions, so it must finish, fail honestly, or park the task for the human.
func Prompt(t *task.Task, o Opts) string {
	extra := ""
	if o.Extra != "" {
		extra = "\n\n补充信息：\n" + o.Extra
	}
	return fmt.Sprintf(`%s，用户不在线，不能提问。任务已经建好：%s（契约 %s，工作目录 %s）。先读契约里的目标和验收命令。%s

按 CLAUDE.md 的流程完成：召回 → 写 PLAN.md → 用 jarvis run 派 worker（cwd 用工作目录）→ jarvis verify %s → 绿了就 jarvis task close %s --summary "..."。
需要用户决定、遇到 G3 或 skill 任务等 land 时：jarvis task set %s --state awaiting_human --note "<卡在哪 / 要用户在终端执行的命令>"。三轮仍红就 close --state failed 并写明原因。不要改 TASK.md。`,
		o.Why, t.ID, filepath.Join(t.Dir, "TASK.md"), t.Workdir(), extra, t.ID, t.ID, t.ID)
}
