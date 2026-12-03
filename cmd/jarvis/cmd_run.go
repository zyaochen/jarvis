package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/bestof"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/verify"
)

func cmdRun(ctx context.Context, args []string) error {
	fs := newFlags("run")
	var s runner.Spec
	taskRef := fs.String("task", "", "task id (records the run in its ledger)")
	promptFile := fs.String("prompt-file", "", "read the prompt from a file")
	schemaFile := fs.String("schema-file", "", "JSON Schema file for structured output")
	agentsFile := fs.String("agents-file", "", "claude --agents JSON file (subagent definitions)")
	fs.StringVar(&s.Preset, "preset", "", "llm-relay preset (see jarvis.json)")
	fs.StringVar(&s.Effort, "effort", "", "low | medium | high | xhigh | max")
	fs.StringVar(&s.Model, "model", "", "override the preset model")
	fs.StringVar(&s.Role, "role", "builder", "builder | reviewer | researcher | redteam | writer")
	fs.StringVar(&s.Cwd, "cwd", "", "working directory (default: task workdir)")
	fs.StringVar(&s.PermissionMode, "permission-mode", "", "override worker_permission_mode")
	fs.BoolVar(&s.ReadOnly, "read-only", false, "no edits (reviewers)")
	context := fs.String("context", "lean", "lean (role's tools only, no skills/MCP) | full (everything, for skill or MCP work)")
	bestOf := fs.Int("best-of", 0, "builders only: run N candidates in separate copies, keep the cheapest that passes acceptance")
	presets := fs.String("presets", "", "with --best-of: comma-separated presets cycled over candidates (default: --preset)")
	hostName := fs.String("host", "", "run the worker on a host from jarvis.json hosts (workdir is synced up and back)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	if err := loadRunInputs(&s, fs.Args(), *promptFile, *schemaFile, *agentsFile); err != nil {
		return err
	}
	switch *context {
	case "lean":
		s.Lean = true
	case "full":
	default:
		return fmt.Errorf("--context must be lean or full, got %q", *context)
	}
	if s.Preset == "" && *presets == "" {
		return fmt.Errorf("--preset is required (one of %s)", presetNames(cfg))
	}
	if s.PermissionMode == "" && !s.ReadOnly {
		s.PermissionMode = cfg.WorkerPermissionMode
	}
	s.Settings = gateSettings(selfPath())
	s.Timeout = time.Duration(cfg.RunTimeoutMin) * time.Minute
	if *bestOf > 0 {
		if *hostName != "" {
			return fmt.Errorf("--best-of runs locally; drop --host")
		}
		return runBestOf(ctx, cfg, s, *taskRef, *bestOf, *presets)
	}
	var res runner.Result
	if *hostName != "" {
		res, err = runRemote(ctx, cfg, s, *taskRef, *hostName)
	} else {
		res, err = runWorker(ctx, cfg, s, *taskRef)
	}
	if err != nil {
		return err
	}
	fmt.Println(res.Text)
	fmt.Fprintf(os.Stderr, "\n[jarvis run] %s %s/%s effort=%s ok=%v %.1fs tokens in=%d out=%d $%.3f %s\n",
		s.Role, s.Preset, res.Client, s.Effort, res.OK, float64(res.Ms)/1000, res.TokensIn, res.TokensOut, res.CostUSD, res.Error)
	if !res.OK {
		return exitError(1)
	}
	return nil
}

func runBestOf(ctx context.Context, cfg home.Config, s runner.Spec, ref string, n int, presets string) error {
	if ref == "" || s.Role != "builder" || s.ReadOnly || s.Cwd != "" {
		return fmt.Errorf("--best-of needs --task, the builder role, and no --read-only or --cwd")
	}
	list := []string{s.Preset}
	if presets != "" {
		list = strings.Split(presets, ",")
	}
	for _, p := range list {
		if _, err := cfg.PresetFor(p); err != nil {
			return err
		}
	}
	round, err := bestof.Run(ctx, cfg, ref, bestof.Opts{N: n, Presets: list, Spec: s})
	for i, c := range round.Candidates {
		mark := "  "
		if i == round.Winner {
			mark = "=>"
		}
		fmt.Printf("%s #%d %-6s green=%-5v tokens=%-8d $%.3f %s\n", mark, c.RunN, c.Preset, c.Green, c.Tokens, c.CostUSD, c.Error)
	}
	if err != nil {
		return err
	}
	if round.Winner < 0 {
		fmt.Println("no candidate passed acceptance; nothing applied")
		return exitError(1)
	}
	fmt.Printf("applied candidate #%d to %s; run `jarvis verify %s` next\n", round.Candidates[round.Winner].RunN, ref, ref)
	return nil
}

func loadRunInputs(s *runner.Spec, rest []string, promptFile, schemaFile, agentsFile string) error {
	s.Prompt = strings.TrimSpace(strings.Join(rest, " "))
	if promptFile != "" {
		raw, err := os.ReadFile(promptFile)
		if err != nil {
			return err
		}
		s.Prompt = strings.TrimSpace(s.Prompt + "\n\n" + string(raw))
	}
	if s.Prompt == "" {
		return fmt.Errorf("empty prompt: pass it after -- or with --prompt-file")
	}
	for _, f := range []struct {
		path string
		dst  *string
	}{{schemaFile, &s.Schema}, {agentsFile, &s.Agents}} {
		if f.path == "" {
			continue
		}
		raw, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		if !json.Valid(raw) {
			return fmt.Errorf("%s is not valid JSON", f.path)
		}
		*f.dst = string(raw)
	}
	return nil
}

func runWorker(ctx context.Context, cfg home.Config, s runner.Spec, taskRef string) (runner.Result, error) {
	if taskRef == "" {
		s.OutDir = home.Path("state", "adhoc-runs")
		s.Name = home.Now().Format("20060102-150405") + "-" + s.Role
		if s.Cwd == "" {
			s.Cwd = "."
		}
		return runner.Run(ctx, cfg, s)
	}
	if err := needsWorktree(taskRef, s); err != nil {
		return runner.Result{}, err
	}
	t, n, err := task.ReserveRun(taskRef)
	if err != nil {
		return runner.Result{}, err
	}
	if s.Cwd == "" {
		s.Cwd = t.Workdir()
	}
	if err := os.MkdirAll(s.Cwd, 0o755); err != nil {
		return runner.Result{}, err
	}
	s.OutDir = filepath.Join(t.Dir, "runs")
	s.Name = fmt.Sprintf("%d-%s", n, s.Role)
	s.Prompt += taskFooter(t)
	res, err := runner.Run(ctx, cfg, s)
	if err != nil {
		return res, err
	}
	return res, task.AddRun(t.ID, runner.Record(n, res))
}

func taskFooter(t *task.Task) string {
	return fmt.Sprintf("\n\n---\n任务 %s 的契约在 %s（目标、边界、验收命令）。工作目录：%s。\n"+
		"结束时用中文简述：做了什么、产物路径、你自己跑过的检查及结果、未解决的问题。不要声称未验证的事情已完成。",
		t.ID, filepath.Join(t.Dir, "TASK.md"), t.Workdir())
}

// gateSettings injects the PreToolUse gate into every Claude worker, so G3
// holds even when a worker runs outside ~/jarvis. bin is the jarvis binary
// as the worker's machine sees it.
func gateSettings(bin string) string {
	settings := map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
		"matcher": "Bash|Write|Edit|MultiEdit|NotebookEdit",
		"hooks":   []any{map[string]any{"type": "command", "command": bin + " gate"}},
	}}}}
	raw, _ := json.Marshal(settings) // static map of strings always marshals
	return string(raw)
}

func selfPath() string {
	if p, err := os.Executable(); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	return "jarvis"
}

func presetNames(cfg home.Config) string {
	var names []string
	for n, p := range cfg.Presets {
		names = append(names, n+"("+p.Client+"/"+p.Family+"/"+p.Tier+")")
	}
	return strings.Join(names, ", ")
}

func cmdCritic(ctx context.Context, args []string) error {
	fs := newFlags("critic")
	var o verify.CriticOpts
	fs.StringVar(&o.Preset, "preset", "ccl", "cheap preset, of another family than the builders")
	fs.IntVar(&o.MinScore, "min", 7, "scores below this are rework")
	if len(args) == 0 {
		return fmt.Errorf("usage: jarvis critic <task> [--preset ccl] [--min 7]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	c, err := verify.Critic(ctx, cfg, args[0], o)
	if err != nil {
		return err
	}
	fmt.Printf("critic %s (%s) score %d/10: %s\n", c.Preset, c.Family, c.Score, strings.ToUpper(c.Verdict))
	for _, f := range c.Findings {
		fmt.Printf("  - %s\n", f)
	}
	if c.Verdict != "pass" {
		return exitError(1)
	}
	return nil
}

func cmdVerify(ctx context.Context, args []string) error {
	fs := newFlags("verify")
	var o verify.Opts
	fs.StringVar(&o.LLMPreset, "llm", "", "also run an independent verifier with this preset (must differ in family from builders)")
	fs.StringVar(&o.Effort, "effort", "high", "verifier effort")
	if len(args) == 0 {
		return fmt.Errorf("usage: jarvis verify <task> [--llm preset]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	v, err := verify.Run(ctx, cfg, args[0], o)
	if err != nil {
		return err
	}
	for _, c := range v.Commands {
		mark := "PASS"
		if c.Exit != 0 {
			mark = fmt.Sprintf("FAIL(exit %d)", c.Exit)
		}
		fmt.Printf("%-12s %s\n", mark, c.Cmd)
		if c.Exit != 0 && c.Tail != "" {
			fmt.Printf("%s\n", indent(c.Tail))
		}
	}
	if v.LLM != nil {
		fmt.Printf("LLM %-8s %s (%s)\n", strings.ToUpper(v.LLM.Verdict), v.LLM.Preset, v.LLM.Family)
		for _, f := range v.LLM.Findings {
			fmt.Printf("  - %s\n", f)
		}
	}
	if !v.Green {
		fmt.Println("RED")
		return exitError(1)
	}
	fmt.Println("GREEN")
	return task.WriteIndex()
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

// needsWorktree keeps writing workers on skill tasks out of the live skill
// checkout: they run in the task's worktree or not at all.
func needsWorktree(ref string, s runner.Spec) error {
	t, err := task.Load(ref)
	if err != nil || t.Kind() != "skill" || s.ReadOnly {
		return err
	}
	if t.Status.Worktree == nil {
		return fmt.Errorf("skill task %s writes only in a worktree: run `jarvis task worktree %s --repo <skill dir>` first", t.ID, t.ID)
	}
	if s.Cwd != "" {
		dir := t.Status.Worktree.Dir(t.ID)
		if rel, err := filepath.Rel(dir, home.Expand(s.Cwd)); err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("skill task %s: --cwd must stay inside its worktree %s", t.ID, dir)
		}
	}
	return nil
}
