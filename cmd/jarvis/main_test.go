package main

import (
	"slices"
	"strings"
	"testing"

	"jarvis/internal/runner"
	"jarvis/internal/task"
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
