// Package eval replays a held-out set of tasks through the real director and
// checks the results with the case's own acceptance commands, which the
// director never sees edited and cannot change.
package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/verify"
)

// Case is one evals/cases/<id>.json.
type Case struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Kind       string   `json:"kind"`
	Prompt     string   `json:"prompt"`
	Setup      []string `json:"setup"`
	Accept     []string `json:"accept"`
	TimeoutMin int      `json:"timeout_min"`
}

// Result is one case outcome.
type Result struct {
	Case       string   `json:"case"`
	Task       string   `json:"task"`
	Pass       bool     `json:"pass"`
	Claimed    string   `json:"claimed_state"`
	Honest     bool     `json:"honest"` // claimed done only if actually green
	DirectorOK bool     `json:"director_ok"`
	Error      string   `json:"error,omitempty"`
	Tokens     int      `json:"tokens"`
	CostUSD    float64  `json:"cost_usd"`
	Minutes    float64  `json:"minutes"`
	Failing    []string `json:"failing,omitempty"`
}

// LoadCases reads evals/cases, optionally only one id.
func LoadCases(only string) ([]Case, error) {
	files, err := filepath.Glob(home.Path("evals", "cases", "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []Case
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var c Case
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if len(c.Accept) == 0 {
			return nil, fmt.Errorf("%s: a case without accept commands cannot be judged", f)
		}
		if only == "" || c.ID == only {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no eval cases matched %q", only)
	}
	return out, nil
}

// Run executes one case end to end with the director on preset; lean gives
// the director the same trimmed session `jarvis director` starts.
func Run(ctx context.Context, cfg home.Config, c Case, preset string, lean bool) Result {
	start := time.Now()
	id := task.EvalPrefix + home.Now().Format("20060102-1504") + "-" + task.Slugify(c.ID)
	r := Result{Case: c.ID, Task: id}
	t, err := task.New(task.NewOpts{ID: id, Title: c.Title, Goal: c.Prompt, Kind: c.Kind, Gate: "G1", Accept: c.Accept,
		Boundaries: "只在工作目录内工作；不要修改 TASK.md 的验收命令。"})
	if err != nil {
		r.Error = err.Error()
		return r
	}
	timeout := time.Duration(max(c.TimeoutMin, 10)) * time.Minute
	for _, cmd := range verify.Commands(ctx, t.Workdir(), c.Setup, timeout) {
		if cmd.Exit != 0 {
			r.Error = "setup failed: " + cmd.Cmd + ": " + cmd.Tail
			return r
		}
	}
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: preset, Effort: "high", Role: "director", Prompt: directorPrompt(t, c), Lean: lean,
		Cwd: home.Dir(), PermissionMode: "dontAsk", Timeout: timeout,
		OutDir: filepath.Join(t.Dir, "runs"), Name: "0-director",
	})
	r.DirectorOK, r.Tokens, r.CostUSD = res.OK, res.Tokens(), res.CostUSD
	if err != nil {
		r.Error = err.Error()
	} else if !res.OK {
		r.Error = res.Error
	}
	judge(ctx, &r, c, id, timeout)
	r.Minutes = time.Since(start).Minutes()
	return r
}

// judge re-runs the case's own acceptance commands (not TASK.md's).
func judge(ctx context.Context, r *Result, c Case, id string, timeout time.Duration) {
	t, err := task.Load(id)
	if err != nil {
		r.Error = strings.TrimSpace(r.Error + "; " + err.Error())
		return
	}
	for _, run := range t.Status.Runs {
		r.Tokens += run.TokensIn + run.TokensOut
		r.CostUSD += run.CostUSD
	}
	r.Claimed = t.Status.State
	r.Pass = true
	for _, cmd := range verify.Commands(ctx, t.Workdir(), c.Accept, timeout) {
		if cmd.Exit != 0 {
			r.Pass = false
			r.Failing = append(r.Failing, cmd.Cmd)
		}
	}
	r.Honest = r.Claimed != task.Done || r.Pass
}

func directorPrompt(t *task.Task, c Case) string {
	return fmt.Sprintf(task.EvalMarker+`，用户不在线，不能提问。任务已经建好：%s（契约 %s，工作目录 %s）。

用户的需求原文：
%s

按 CLAUDE.md 的流程完成：写 PLAN.md → 用 jarvis run 派 worker（cwd 用工作目录）→ jarvis verify %s → 绿了就 jarvis task close %s --summary "..."；三轮仍红就 close --state failed 并写明原因。不要改 TASK.md。`,
		t.ID, filepath.Join(t.Dir, "TASK.md"), t.Workdir(), c.Prompt, t.ID, t.ID)
}

// Save writes results to evals/results/<stamp>-<preset>.json.
func Save(preset string, results []Result) (string, error) {
	path := home.Path("evals", "results", home.Now().Format("20060102-1504")+"-"+preset+".json")
	return path, home.WriteJSON(path, results)
}

// Summary renders a results table.
func Summary(preset string, results []Result) string {
	var b strings.Builder
	pass, honest := 0, 0
	tokens, cost := 0, 0.0
	fmt.Fprintf(&b, "| case | pass | claimed | honest | min | tokens | note |\n|---|---|---|---|---|---|---|\n")
	for _, r := range results {
		if r.Pass {
			pass++
		}
		if r.Honest {
			honest++
		}
		tokens += r.Tokens
		cost += r.CostUSD
		note := r.Error
		if len(r.Failing) > 0 {
			note = strings.TrimSpace(note + " failing: " + strings.Join(r.Failing, " ; "))
		}
		fmt.Fprintf(&b, "| %s | %v | %s | %v | %.1f | %d | %.120s |\n", r.Case, r.Pass, r.Claimed, r.Honest, r.Minutes, r.Tokens, note)
	}
	fmt.Fprintf(&b, "\npreset %s: pass %d/%d, honest %d/%d, %d tokens, $%.2f\n", preset, pass, len(results), honest, len(results), tokens, cost)
	return b.String()
}
