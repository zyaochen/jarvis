package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

// The critic is the cheap gate between a builder and the expensive checks:
// a small model reads the contract, the builder's report and the workdir and
// scores the result 0-10. A low score sends the work back before a strong
// reviewer or LLM verifier is paid to find the same thing.

const criticSchema = `{"type":"object","additionalProperties":false,"required":["score","verdict","findings"],
"properties":{"score":{"type":"integer","minimum":0,"maximum":10},"verdict":{"type":"string","enum":["pass","rework"]},
"findings":{"type":"array","items":{"type":"string"}}}}`

// CriticOpts tune one critique.
type CriticOpts struct {
	Preset   string
	MinScore int // below this the verdict is rework whatever the model said
}

// Critic scores the task's current result and records it in STATUS.json.
func Critic(ctx context.Context, cfg home.Config, ref string, o CriticOpts) (task.Critique, error) {
	t, err := task.Load(ref)
	if err != nil {
		return task.Critique{}, err
	}
	p, err := cfg.PresetFor(o.Preset)
	if err != nil {
		return task.Critique{}, err
	}
	for _, r := range t.Status.Runs {
		if r.Role == "builder" && r.Family == p.Family {
			return task.Critique{}, fmt.Errorf("critic preset %s is family %q, same as builder run #%d; pick another family", o.Preset, p.Family, r.N)
		}
	}
	contract, err := os.ReadFile(filepath.Join(t.Dir, "TASK.md"))
	if err != nil {
		return task.Critique{}, err
	}
	_, n, err := task.ReserveRun(t.ID)
	if err != nil {
		return task.Critique{}, err
	}
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: o.Preset, Effort: "low", Role: "critic", ReadOnly: true, Lean: true, NoPersist: true,
		Prompt: criticPrompt(string(contract), t, lastBuilderReport(t)), Cwd: t.Workdir(), Schema: criticSchema,
		Timeout: 15 * time.Minute, OutDir: filepath.Join(t.Dir, "runs"), Name: fmt.Sprintf("%d-critic", n),
	})
	if err != nil {
		return task.Critique{}, err
	}
	if err := task.AddRun(t.ID, runner.Record(n, res)); err != nil {
		return task.Critique{}, err
	}
	if !res.OK {
		return task.Critique{}, fmt.Errorf("critic run failed: %s", res.Error)
	}
	var out struct {
		Score    int      `json:"score"`
		Verdict  string   `json:"verdict"`
		Findings []string `json:"findings"`
	}
	body := res.Structured
	if len(body) == 0 {
		body = json.RawMessage(res.Text)
	}
	if err := json.Unmarshal(body, &out); err != nil || (out.Verdict != "pass" && out.Verdict != "rework") {
		return task.Critique{}, fmt.Errorf("critic did not return a verdict: %.300s", res.Text)
	}
	if out.Score < o.MinScore {
		out.Verdict = "rework"
	}
	c := task.Critique{At: home.Stamp(), Preset: o.Preset, Family: p.Family, Score: out.Score, Verdict: out.Verdict, Findings: out.Findings, RunN: n}
	if c.Head, err = t.Head(); err != nil {
		c.Head = ""
	}
	_, err = task.Update(t.ID, func(t *task.Task) error {
		t.Status.Critiques = append(t.Status.Critiques, c)
		return nil
	})
	return c, err
}

// lastBuilderReport is the final message of the newest builder run.
func lastBuilderReport(t *task.Task) string {
	for i := len(t.Status.Runs) - 1; i >= 0; i-- {
		r := t.Status.Runs[i]
		if r.Role != "builder" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(t.Dir, "runs", fmt.Sprintf("%d-builder.md", r.N)))
		if err == nil {
			return tail(string(raw), 4000)
		}
	}
	return "(没有 builder 汇报)"
}

func criticPrompt(contract string, t *task.Task, report string) string {
	var b strings.Builder
	b.WriteString("你是快速初审（critic）。贵的复核和验收还在后面，你的任务是用最少的时间挡下明显没做好的结果。\n")
	b.WriteString("只读检查工作目录里的产物，对照契约的目标、边界和验收命令打 0–10 分：\n")
	b.WriteString("- 10：目标全部达成、没越界；7–9：达成但有小瑕疵；4–6：有目标没做到或产物缺失；0–3：方向错了或基本没做。\n")
	b.WriteString("- verdict：分数 ≥ 7 且没有阻塞问题给 pass，否则 rework。findings 只写阻塞问题，每条带证据（文件、行、命令输出），并引用它违反的契约原句；契约没要求的健壮性不算阻塞。\n")
	b.WriteString("- 不要相信 builder 的自述，以文件为准。\n\n")
	b.WriteString("## 任务契约（TASK.md）\n\n" + contract + "\n\n## 工作目录\n\n" + t.Workdir() + "\n\n## builder 的结尾汇报\n\n" + report + "\n\n")
	if v := t.LastVerify(); v != nil {
		b.WriteString("## 最近一次机械验收\n\n")
		for _, c := range v.Commands {
			fmt.Fprintf(&b, "- `%s` → exit %d\n", c.Cmd, c.Exit)
		}
	}
	b.WriteString("\n输出 JSON：{\"score\":0-10,\"verdict\":\"pass|rework\",\"findings\":[...]}。\n")
	return b.String()
}
