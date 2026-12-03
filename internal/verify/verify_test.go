package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

func newTask(t *testing.T, accept ...string) *task.Task {
	t.Helper()
	t.Setenv("JARVIS_HOME", t.TempDir())
	tk, err := task.New(task.NewOpts{Title: "t", Goal: "g", Accept: accept})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestMechanicalRedThenGreen(t *testing.T) {
	tk := newTask(t, "test -s out.txt", "grep -q hello out.txt")
	cfg := home.Default()
	v, err := Run(context.Background(), cfg, tk.ID, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Green || v.Commands[0].Exit == 0 {
		t.Fatalf("missing file must be red: %+v", v)
	}
	if err := os.WriteFile(filepath.Join(tk.Workdir(), "out.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err = Run(context.Background(), cfg, tk.ID, Opts{})
	if err != nil || !v.Green {
		t.Fatalf("want green: %+v %v", v, err)
	}
	got, _ := task.Load(tk.ID)
	if got.Status.State != task.Verified || len(got.Status.Verifies) != 2 {
		t.Fatalf("state=%s verifies=%d", got.Status.State, len(got.Status.Verifies))
	}
}

func TestNoAcceptanceIsAnError(t *testing.T) {
	tk := newTask(t)
	if _, err := Run(context.Background(), home.Default(), tk.ID, Opts{}); err == nil {
		t.Fatal("verify without acceptance must fail loudly")
	}
}

func TestLLMVerifierMustBeAnotherFamily(t *testing.T) {
	tk := newTask(t, "true")
	if err := task.AddRun(tk.ID, task.Run{N: 1, Role: "builder", Preset: "cta", Family: "claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), home.Default(), tk.ID, Opts{LLMPreset: "ccm"}); err == nil || !strings.Contains(err.Error(), "same as builder") {
		t.Fatalf("same-family verifier must be refused, got %v", err)
	}
	fakebin.ClaudeResult(t, "", `{"verdict":"fail","findings":["README lacks 限制 section"]}`)
	v, err := Run(context.Background(), home.Default(), tk.ID, Opts{LLMPreset: "ccl"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Green || v.LLM == nil || v.LLM.Verdict != "fail" || v.LLM.Family != "kimi" {
		t.Fatalf("llm fail must turn red: %+v", v)
	}
}

func TestTimeout(t *testing.T) {
	r := runCmd(context.Background(), t.TempDir(), "sleep 5", 200_000_000)
	if r.Exit != -1 || !strings.Contains(r.Tail, "timed out") {
		t.Fatalf("timeout: %+v", r)
	}
}

func TestCriticScoresAndRecords(t *testing.T) {
	tk := newTask(t, "true")
	if err := task.AddRun(tk.ID, task.Run{N: 1, Role: "builder", Preset: "cta", Family: "claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Critic(context.Background(), home.Default(), tk.ID, CriticOpts{Preset: "ccm", MinScore: 7}); err == nil {
		t.Fatal("a same-family critic must be refused")
	}
	fakebin.ClaudeResult(t, "", `{"score":5,"verdict":"pass","findings":["summary.json lacks the total field"]}`)
	c, err := Critic(context.Background(), home.Default(), tk.ID, CriticOpts{Preset: "ccl", MinScore: 7})
	if err != nil {
		t.Fatal(err)
	}
	if c.Verdict != "rework" || c.Score != 5 {
		t.Fatalf("a score under --min is rework whatever the model said: %+v", c)
	}
	got, _ := task.Load(tk.ID)
	if len(got.Status.Critiques) != 1 || got.Status.Runs[len(got.Status.Runs)-1].Role != "critic" {
		t.Fatalf("critique not recorded: %+v", got.Status)
	}
}
