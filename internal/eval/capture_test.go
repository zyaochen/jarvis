package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/recall"
	"github.com/zyaochen/jarvis/internal/task"
)

func setHome(t *testing.T) home.Config {
	t.Helper()
	t.Setenv("JARVIS_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	if out, err := exec.Command("git", "init", "-q", home.Dir()).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s", out)
	}
	cfg := home.Default()
	cfg.VerifyTimeoutSec = 30
	return cfg
}

// doneTask makes a task over workdir (snapshotted now), then simulates the
// work and a green verify.
func doneTask(t *testing.T, workdir string, accept []string, work func(dir string)) *task.Task {
	t.Helper()
	tk, err := task.New(task.NewOpts{Slug: "csv agg", Title: "Aggregate", Goal: "write summary.json from input.csv",
		Boundaries: "only the workdir", Workdir: workdir, Accept: accept})
	if err != nil {
		t.Fatal(err)
	}
	work(tk.Workdir())
	if _, err := task.Update(tk.ID, func(t *task.Task) error {
		t.Status.State = task.Done
		t.Status.Verifies = append(t.Status.Verifies, task.Verify{Green: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tk
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureApproveAndFreeze(t *testing.T) {
	cfg := setHome(t)
	wd := t.TempDir()
	write(t, filepath.Join(wd, "input.csv"), "us,1\n")
	tk := doneTask(t, wd, []string{"test -s " + wd + "/summary.json"}, func(dir string) {
		write(t, filepath.Join(dir, "summary.json"), "{}")
	})
	if tk.Status.Start == nil || tk.Status.Start.Archive == "" {
		t.Fatalf("a plain workdir must be snapshotted at creation: %+v", tk.Status.Start)
	}
	c, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Case.ID != "csv-agg" || !c.Case.Draft || c.Case.Accept[0] != "test -s summary.json" ||
		!strings.Contains(c.Case.Prompt, "write summary.json") || !strings.Contains(c.Case.Prompt, "only the workdir") {
		t.Fatalf("draft: %+v", c.Case)
	}
	if _, err := LoadCases("csv-agg"); err == nil {
		t.Fatal("a draft must not run")
	}
	if _, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{ID: "again"}); err == nil {
		t.Fatal("a task is captured once")
	}

	// The setup replays the start state: input.csv, not the result.
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", c.Case.Setup[0])
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "input.csv")); err != nil {
		t.Fatal("setup lost input.csv")
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.json")); err == nil {
		t.Fatal("setup must not contain the result")
	}

	if _, err := Approve("csv-agg"); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadCases("csv-agg"); err != nil || len(got) != 1 {
		t.Fatalf("approved case must run: %v", err)
	}
	raw, _ := os.ReadFile(c.Path)
	write(t, c.Path, strings.Replace(string(raw), "write summary.json", "write anything", 1))
	if _, err := LoadCases("csv-agg"); err == nil || !strings.Contains(err.Error(), "changed after it was approved") {
		t.Fatalf("an edited approved case must stop running: %v", err)
	}
}

func TestCaptureRejectsVacuousAcceptance(t *testing.T) {
	cfg := setHome(t)
	tk := doneTask(t, "", []string{"true"}, func(string) {})
	if tk.Status.Start == nil || !tk.Status.Start.Empty {
		t.Fatalf("a default workdir starts empty: %+v", tk.Status.Start)
	}
	if _, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{}); err == nil || !strings.Contains(err.Error(), "already passes") {
		t.Fatalf("acceptance that passes on the start state must be refused: %v", err)
	}
	if _, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{Force: true}); err != nil {
		t.Fatalf("--force keeps it: %v", err)
	}
}

func TestCaptureNeedsADoneGreenTask(t *testing.T) {
	cfg := setHome(t)
	tk, err := task.New(task.NewOpts{Title: "open", Goal: "g", Accept: []string{"false"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{}); err == nil {
		t.Fatal("an open task cannot become a case")
	}
}

func TestCaptureFromGitWorkdir(t *testing.T) {
	cfg := setHome(t)
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	write(t, filepath.Join(repo, "app", "main.go"), "package main\n")
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "app"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	tk := doneTask(t, filepath.Join(repo, "app"), []string{"test -f done.txt && test -f main.go"}, func(dir string) {
		write(t, filepath.Join(dir, "done.txt"), "x")
	})
	if st := tk.Status.Start; st == nil || st.Commit == "" || st.Sub != "app" {
		t.Fatalf("git start: %+v", st)
	}
	c, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Case.Setup[0], "git -C") || !strings.Contains(c.Case.Setup[0], ":app") {
		t.Fatalf("setup: %q", c.Case.Setup)
	}
}

func TestRecallHidesHeldOutTasksDuringEvals(t *testing.T) {
	cfg := setHome(t)
	cfg.MemoryDir = t.TempDir()
	tk := doneTask(t, "", []string{"test -s summary.json"}, func(dir string) { write(t, filepath.Join(dir, "summary.json"), "{}") })
	write(t, home.Path("episodes", "2026-12-01", "e.md"), "# zebra notes\n\nworked on "+tk.ID+" zebra\n")
	if _, err := Capture(context.Background(), cfg, tk.ID, CaptureOpts{}); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		hits, err := recall.Search(cfg, "aggregate summary zebra", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(hits)
	}
	if n := count(); n != 2 {
		t.Fatalf("outside evals the task and the episode are found, got %d", n)
	}
	t.Setenv(task.HeldOutEnv, "csv-agg")
	if n := count(); n != 0 {
		t.Fatalf("inside an eval the captured task and episodes naming it are hidden, got %d", n)
	}
}

func TestRunMarksTheDirectorAsAnEval(t *testing.T) {
	cfg := setHome(t)
	log := filepath.Join(t.TempDir(), "env.log")
	fakebin.Install(t, "llm-relay", `cat > /dev/null; echo "EVAL=$JARVIS_EVAL" >> '`+log+`'
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","total_cost_usd":0,"usage":{"input_tokens":1,"output_tokens":1}}'`)
	r := Run(context.Background(), cfg, Case{ID: "c1", Title: "c", Prompt: "p", Accept: []string{"true"}}, "cta", true)
	raw, _ := os.ReadFile(log)
	if !strings.Contains(string(raw), "EVAL=c1") {
		t.Fatalf("director env lacks %s: %q (%+v)", task.HeldOutEnv, raw, r)
	}
	if r.Variant["director"] == "" || r.Variant["jarvis"] == "" {
		t.Fatalf("result must carry the variant: %+v", r.Variant)
	}
}

func TestPortableAcceptWarnsOnOutsidePaths(t *testing.T) {
	setHome(t)
	tk, err := task.New(task.NewOpts{Title: "t", Goal: "g", Accept: []string{"test -f ~/x", "grep -q a $HOME/y", "test -f /home/u/z", "go test ./..."}})
	if err != nil {
		t.Fatal(err)
	}
	cmds, warns := portableAccept(tk)
	if len(cmds) != 4 || len(warns) != 3 {
		t.Fatalf("want 3 warnings, got %q", warns)
	}
}
