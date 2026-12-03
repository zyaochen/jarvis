package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/tick"
)

func TestFlagsInterleaveWithPositionals(t *testing.T) {
	fs := newFlags("t")
	title := fs.String("title", "", "")
	var acc multi
	fs.Var(&acc, "accept", "")
	err := fs.Parse([]string{"my-slug", "--title", "T", "--accept", "go test", "more", "--", "--not-a-flag", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if *title != "T" || len(acc) != 1 || !slices.Equal(fs.Args(), []string{"my-slug", "more", "--not-a-flag", "x"}) {
		t.Fatalf("title=%q accept=%q args=%q", *title, acc, fs.Args())
	}
}

func TestSkillWorkersNeedAWorktree(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	tk, err := task.New(task.NewOpts{Title: "skill", Goal: "g", Kind: "skill"})
	if err != nil {
		t.Fatal(err)
	}
	if err := needsWorktree(tk.ID, runner.Spec{Role: "builder"}); err == nil || !strings.Contains(err.Error(), "jarvis task worktree") {
		t.Fatalf("builder without worktree: %v", err)
	}
	if err := needsWorktree(tk.ID, runner.Spec{Role: "researcher", ReadOnly: true}); err != nil {
		t.Fatalf("read-only workers may look first: %v", err)
	}
	doc, err := task.New(task.NewOpts{Title: "doc", Goal: "g", Kind: "doc"})
	if err != nil {
		t.Fatal(err)
	}
	if err := needsWorktree(doc.ID, runner.Spec{Role: "builder"}); err != nil {
		t.Fatalf("other kinds are unaffected: %v", err)
	}
}

// gitIdentity lets test homes commit without a global git config.
func gitIdentity(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
}

func TestInitSeedsASeparateHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("JARVIS_HOME", filepath.Join(t.TempDir(), "jarvis"))
	t.Setenv("PATH", "/usr/bin:/bin") // no lark-cli: briefs stay local
	gitIdentity(t)
	if err := cmdInit(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"CLAUDE.md", ".gitignore", "jarvis.json", ".claude/settings.json", ".git"} {
		if _, err := os.Stat(home.Path(p)); err != nil {
			t.Fatalf("init did not create %s: %v", p, err)
		}
	}
	cases, err := filepath.Glob(home.Path("evals", "cases", "*.json"))
	if err != nil || len(cases) == 0 {
		t.Fatalf("init did not seed eval cases: %v %v", cases, err)
	}
	if err := sendBrief(context.Background(), home.Default(), "2026-12-01", false); err != nil {
		t.Fatalf("a brief without brief.user_id must be saved, not fail: %v", err)
	}
	if out, err := gitx.Run(home.Dir(), "log", "--format=%s", "--", "episodes"); err != nil || out == "" {
		t.Fatalf("brief was not committed: %v %q", err, out)
	}
	// Re-running init keeps every file, including edits.
	if err := os.WriteFile(home.Path("CLAUDE.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(home.Path("CLAUDE.md")); string(b) != "mine\n" {
		t.Fatalf("init overwrote CLAUDE.md: %q", b)
	}
}

func TestDispatchParksATaskTheDirectorLeftOpen(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	if err := home.WriteJSON(home.Path("jarvis.json"), home.Default()); err != nil {
		t.Fatal(err)
	}
	fakebin.ClaudeResult(t, "I wrote a plan and stopped.", "")
	tk, err := task.New(task.NewOpts{Title: "T", Goal: "g", Accept: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdDispatch(context.Background(), []string{tk.ID}); err != nil {
		t.Fatal(err)
	}
	after, err := task.Load(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status.State != task.AwaitingHuman || len(after.Status.Runs) != 1 || after.Status.Runs[0].Role != "director" {
		t.Fatalf("an unfinished background task must be parked for the human: %+v", after.Status)
	}
	if _, err := os.Stat(filepath.Join(tick.PidDir(), tk.ID+".pid")); !os.IsNotExist(err) {
		t.Fatalf("pid file should be gone: %v", err)
	}
}

func TestRunOnHostSyncsTheWorkdirBack(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	cfg := home.Default()
	cfg.Hosts = map[string]home.Host{"dev": {SSH: "devbox", Root: t.TempDir()}}
	if err := home.WriteJSON(home.Path("jarvis.json"), cfg); err != nil {
		t.Fatal(err)
	}
	fakebin.LocalSSH(t, "devbox")
	fakebin.Install(t, "llm-relay", `cat > /dev/null; echo built > out.txt
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","total_cost_usd":0.02,"usage":{"input_tokens":1,"output_tokens":1}}'`)
	tk, err := task.New(task.NewOpts{Title: "T", Goal: "g", Accept: []string{"test -s out.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdRun(context.Background(), []string{"--task", tk.ID, "--preset", "cta", "--host", "dev", "--", "build"}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(tk.Workdir(), "out.txt")); err != nil || string(raw) != "built\n" {
		t.Fatalf("result not pulled back: %q %v", raw, err)
	}
	after, err := task.Load(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Status.Runs) != 1 || after.Status.Runs[0].Host != "devbox" {
		t.Fatalf("run must record the host: %+v", after.Status.Runs)
	}
	if err := cmdRun(context.Background(), []string{"--task", tk.ID, "--preset", "cta", "--host", "nope", "--", "x"}); err == nil {
		t.Fatal("unknown host must fail")
	}
}
