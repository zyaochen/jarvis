// Package bestof runs N builders on the same task in separate copies of the
// workdir, judges each copy with the task's own acceptance commands, and
// applies the cheapest green one to the real workdir.
package bestof

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/verify"
)

// Opts are one best-of round. Spec is the builder spec without Cwd, Preset,
// OutDir and Name, which are set per candidate.
type Opts struct {
	N       int
	Presets []string // cycled over candidates
	Spec    runner.Spec
}

type cand struct {
	dir, cwd string
	runN     int
	preset   string
	res      runner.Result
	green    bool
	err      error
}

// Run performs the round and records it in STATUS.json.
func Run(ctx context.Context, cfg home.Config, ref string, o Opts) (task.BestOf, error) {
	t, err := task.Load(ref)
	if err != nil {
		return task.BestOf{}, err
	}
	switch {
	case o.N < 2:
		return task.BestOf{}, errors.New("--best-of needs at least 2")
	case len(o.Presets) == 0:
		return task.BestOf{}, errors.New("no preset")
	case len(t.Accept()) == 0:
		return task.BestOf{}, fmt.Errorf("task %s has no acceptance commands; best-of judges candidates by them", t.ID)
	case t.Kind() == "skill":
		return task.BestOf{}, errors.New("best-of is not available for skill tasks (they write only in their worktree)")
	}
	wd := t.Workdir()
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return task.BestOf{}, err
	}
	top, rel, err := repoOf(wd)
	if err != nil {
		return task.BestOf{}, err
	}
	root := filepath.Join(t.Dir, "cand")
	cands := make([]*cand, o.N)
	defer cleanup(top, root, cands)
	for i := range cands {
		c := &cand{dir: filepath.Join(root, fmt.Sprint(i+1)), preset: o.Presets[i%len(o.Presets)]}
		cands[i] = c
		if err := prepare(top, wd, c.dir); err != nil {
			return task.BestOf{}, fmt.Errorf("candidate %d: %w", i+1, err)
		}
		c.cwd = filepath.Join(c.dir, rel)
	}
	timeout := time.Duration(cfg.VerifyTimeoutSec) * time.Second
	var wg sync.WaitGroup
	for i, c := range cands {
		wg.Add(1)
		go func(i int, c *cand) {
			defer wg.Done()
			c.err = runOne(ctx, cfg, t, o, i, c, timeout)
		}(i, c)
	}
	wg.Wait()
	round := task.BestOf{At: home.Stamp(), Winner: -1}
	for i, c := range cands {
		cd := task.Candidate{RunN: c.runN, Preset: c.preset, Green: c.green, Tokens: c.res.Tokens(), CostUSD: c.res.CostUSD}
		if c.err != nil {
			cd.Error = c.err.Error()
		}
		round.Candidates = append(round.Candidates, cd)
		if c.green && (round.Winner < 0 || cheaper(cd, round.Candidates[round.Winner])) {
			round.Winner = i
		}
	}
	var applyErr error
	if round.Winner >= 0 {
		applyErr = apply(top, wd, cands[round.Winner])
		if applyErr != nil {
			round.Winner = -1
		}
	}
	_, err = task.Update(t.ID, func(t *task.Task) error {
		t.Status.BestOf = append(t.Status.BestOf, round)
		return nil
	})
	return round, errors.Join(applyErr, err)
}

func cheaper(a, b task.Candidate) bool {
	if a.CostUSD != b.CostUSD {
		return a.CostUSD < b.CostUSD
	}
	return a.Tokens < b.Tokens
}

func runOne(ctx context.Context, cfg home.Config, t *task.Task, o Opts, i int, c *cand, timeout time.Duration) error {
	_, n, err := task.ReserveRun(t.ID)
	if err != nil {
		return err
	}
	c.runN = n
	s := o.Spec
	s.Preset, s.Cwd = c.preset, c.cwd
	s.OutDir, s.Name = filepath.Join(t.Dir, "runs"), fmt.Sprintf("%d-builder", n)
	s.Prompt += fmt.Sprintf("\n\n---\n任务 %s 的契约在 %s（目标、边界、验收命令）。你是 %d 个并行候选中的第 %d 个，只在 %s 里工作；"+
		"验收命令会在这个目录里跑，最便宜的绿色候选会被采用。\n结束时用中文简述：做了什么、产物路径、你自己跑过的检查及结果、未解决的问题。",
		t.ID, filepath.Join(t.Dir, "TASK.md"), o.N, i+1, c.cwd)
	c.res, err = runner.Run(ctx, cfg, s)
	if err != nil {
		return err
	}
	if err := task.AddRun(t.ID, runner.Record(n, c.res)); err != nil {
		return err
	}
	c.green = c.res.OK
	for _, r := range verify.Commands(ctx, c.cwd, t.Accept(), timeout) {
		if r.Exit != 0 {
			c.green = false
		}
	}
	return nil
}

// repoOf returns the git top level of wd and wd's path inside it, or ("",
// ".") when wd is a plain directory. The Jarvis home is a repo too, but a
// default workdir (tasks/<id>/work) is treated as plain: worktrees of the
// whole home would be the wrong unit.
func repoOf(wd string) (string, string, error) {
	top, err := gitx.Run(wd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", ".", nil
	}
	real, err := filepath.EvalSymlinks(wd)
	if err != nil {
		return "", "", err
	}
	if h, err := filepath.EvalSymlinks(home.Dir()); err == nil && h == top {
		return "", ".", nil
	}
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return "", "", err
	}
	if out, _ := gitx.Run(top, "status", "--porcelain"); out != "" {
		return "", "", fmt.Errorf("%s has uncommitted changes; candidates start from HEAD, so commit or stash first", top)
	}
	return top, rel, nil
}

// prepare makes a candidate copy: a detached worktree for a repo, a plain
// copy otherwise.
func prepare(top, wd, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if top != "" {
		if out, err := gitx.Run(top, "worktree", "add", "--detach", dir, "HEAD"); err != nil {
			return fmt.Errorf("git worktree add: %v: %s", err, out)
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return run("", nil, "cp", "-R", wd+"/.", dir)
}

// apply brings the winner into the real workdir: as a patch for a repo (so
// ignored files there, like dependencies, are untouched), by sync otherwise.
func apply(top, wd string, c *cand) error {
	if top == "" {
		return run("", nil, "rsync", "-a", "--delete", c.dir+"/", wd+"/")
	}
	if out, err := gitx.Run(c.dir, "add", "-A"); err != nil {
		return fmt.Errorf("git add in candidate: %v: %s", err, out)
	}
	var patch bytes.Buffer
	cmd := exec.Command("git", "-C", c.dir, "diff", "--cached", "--binary", "HEAD")
	cmd.Stdout = &patch
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git diff in candidate: %w", err)
	}
	if patch.Len() == 0 {
		return nil
	}
	return run(top, &patch, "git", "apply", "--binary", "-")
}

func cleanup(top, root string, cands []*cand) {
	for _, c := range cands {
		if c != nil && top != "" {
			gitx.Run(top, "worktree", "remove", "--force", c.dir) //nolint:errcheck // RemoveAll below; prune catches the rest
		}
	}
	if top != "" {
		gitx.Run(top, "worktree", "prune") //nolint:errcheck // best effort
	}
	os.RemoveAll(root) //nolint:errcheck // scratch copies; leftovers are harmless
}

func run(dir string, stdin *bytes.Buffer, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = stdin
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
