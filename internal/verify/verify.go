// Package verify runs a task's mechanical acceptance commands and, on demand,
// an independent LLM verifier from a different model family.
package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

// Opts control one verification.
type Opts struct {
	LLMPreset string // empty = mechanical only
	Effort    string
}

// Run verifies a task and records the result in STATUS.json.
func Run(ctx context.Context, cfg home.Config, ref string, o Opts) (task.Verify, error) {
	t, err := task.Load(ref)
	if err != nil {
		return task.Verify{}, err
	}
	cmds := t.Accept()
	if len(cmds) == 0 && o.LLMPreset == "" {
		return task.Verify{}, fmt.Errorf("task %s has no acceptance commands; add `accept:` lines to TASK.md or use --llm", t.ID)
	}
	v := task.Verify{At: home.Stamp(), Green: true}
	if v.Head, err = t.Head(); err != nil {
		return v, fmt.Errorf("task %s worktree: %s", t.ID, v.Head)
	}
	v.Commands = Commands(ctx, t.Workdir(), cmds, time.Duration(cfg.VerifyTimeoutSec)*time.Second)
	for _, r := range v.Commands {
		if r.Exit != 0 {
			v.Green = false
		}
	}
	if o.LLMPreset != "" {
		verdict, err := llmVerify(ctx, cfg, t, v.Commands, o)
		if err != nil {
			return v, err
		}
		v.LLM = verdict
		if verdict.Verdict != "pass" {
			v.Green = false
		}
	}
	_, err = task.Update(t.ID, func(t *task.Task) error {
		t.Status.Verifies = append(t.Status.Verifies, v)
		switch {
		case v.Green:
			t.Status.State = task.Verified
		case t.Status.State == task.Verified:
			t.Status.State = task.Open
		}
		return nil
	})
	return v, err
}

// Commands runs each command in dir and returns every result.
func Commands(ctx context.Context, dir string, cmds []string, timeout time.Duration) []task.CmdResult {
	out := make([]task.CmdResult, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, runCmd(ctx, dir, c, timeout))
	}
	return out
}

// runCmd executes one acceptance command through sh -c. The commands come
// from the task contract the director wrote, exactly like its own Bash tool.
func runCmd(ctx context.Context, dir, command string, timeout time.Duration) task.CmdResult {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	cmd := exec.CommandContext(ctx, "sh", "-c", command) // noqa: shell reason: acceptance commands are shell by contract
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	r := task.CmdResult{Cmd: command, Ms: time.Since(start).Milliseconds(), Tail: tail(out.String(), 1500)}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		r.Exit = exitErr.ExitCode()
	default:
		r.Exit = -1
		r.Tail = strings.TrimSpace(r.Tail + "\n" + err.Error())
	}
	if ctx.Err() != nil {
		r.Exit = -1
		r.Tail = strings.TrimSpace(r.Tail + "\ntimed out after " + timeout.String())
	}
	return r
}

const verdictSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["pass","fail"]},"findings":{"type":"array","items":{"type":"string"}}},"required":["verdict","findings"],"additionalProperties":false}`

func llmVerify(ctx context.Context, cfg home.Config, t *task.Task, cmds []task.CmdResult, o Opts) (*task.LLMVerdict, error) {
	p, err := cfg.PresetFor(o.LLMPreset)
	if err != nil {
		return nil, err
	}
	for _, r := range t.Status.Runs {
		if r.Role == "builder" && r.Family == p.Family {
			return nil, fmt.Errorf("verifier preset %s is family %q, same as builder run #%d; pick another family", o.LLMPreset, p.Family, r.N)
		}
	}
	contract, err := os.ReadFile(filepath.Join(t.Dir, "TASK.md"))
	if err != nil {
		return nil, err
	}
	_, n, err := task.ReserveRun(t.ID)
	if err != nil {
		return nil, err
	}
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: o.LLMPreset, Effort: o.Effort, Role: "verifier", ReadOnly: true, Lean: true, NoPersist: true,
		Prompt: verifierPrompt(string(contract), t.Workdir(), cmds), Cwd: t.Workdir(), Schema: verdictSchema,
		Timeout: time.Duration(cfg.RunTimeoutMin) * time.Minute,
		OutDir:  filepath.Join(t.Dir, "runs"), Name: fmt.Sprintf("%d-verifier", n),
	})
	if err != nil {
		return nil, err
	}
	if err := task.AddRun(t.ID, runner.Record(n, res)); err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, fmt.Errorf("verifier run failed: %s", res.Error)
	}
	var out struct {
		Verdict  string   `json:"verdict"`
		Findings []string `json:"findings"`
	}
	body := res.Structured
	if len(body) == 0 {
		body = json.RawMessage(res.Text)
	}
	if err := json.Unmarshal(body, &out); err != nil || (out.Verdict != "pass" && out.Verdict != "fail") {
		return nil, fmt.Errorf("verifier did not return a verdict: %.300s", res.Text)
	}
	return &task.LLMVerdict{Preset: o.LLMPreset, Family: p.Family, Verdict: out.Verdict, Findings: out.Findings, RunN: n}, nil
}

func verifierPrompt(contract, workdir string, cmds []task.CmdResult) string {
	var b strings.Builder
	b.WriteString("你是独立验收员（verifier）。你没有参与实现，也看不到实现者的推理。只依据下面的任务契约，检查工作目录里的实际产物是否满足目标与边界。\n")
	b.WriteString("规则：只读检查；默认怀疑；任何一条目标未满足、越过边界、或产物缺失都判 fail；findings 写具体证据（文件、行、命令输出）。\n")
	b.WriteString("你在只读沙箱里，可能没有临时目录、缓存目录和网络。机械验收命令已经在可写环境里跑过，结果附在下面，以它为准；你自己复跑只因环境限制（只读、无 tmp、缺依赖、无网络）失败时，不据此判 fail，在 findings 里注明即可。\n\n")
	b.WriteString("## 任务契约（TASK.md）\n\n" + contract + "\n\n## 工作目录\n\n" + workdir + "\n\n## 机械验收结果\n\n")
	if len(cmds) == 0 {
		b.WriteString("(无机械验收命令)\n")
	}
	for _, c := range cmds {
		fmt.Fprintf(&b, "- `%s` → exit %d\n```\n%s\n```\n", c.Cmd, c.Exit, c.Tail)
	}
	b.WriteString("\n输出 JSON：{\"verdict\":\"pass|fail\",\"findings\":[...]}。\n")
	return b.String()
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
