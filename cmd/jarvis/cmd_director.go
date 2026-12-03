package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
)

// cmdDirector replaces this process with an interactive director session.
// Lean by default: the director only plans, dispatches and verifies through
// jarvis, so it needs the file tools and Bash, not skills or MCP (workers
// get those with `jarvis run --context full`).
func cmdDirector(_ context.Context, args []string) error {
	fs := newFlags("director")
	preset := fs.String("preset", "cta", "llm-relay preset for the director")
	ctxMode := fs.String("context", "lean", "lean | full")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	if p, err := cfg.PresetFor(*preset); err != nil {
		return err
	} else if p.Client != "claude" {
		return fmt.Errorf("the director runs on Claude Code; preset %s is %s", *preset, p.Client)
	}
	argv := []string{"llm-relay", "run", *preset}
	switch *ctxMode {
	case "lean":
		argv = append(argv, runner.LeanFlags(runner.Spec{Role: "director"})...)
	case "full":
	default:
		return fmt.Errorf("--context must be lean or full, got %q", *ctxMode)
	}
	argv = append(argv, fs.Args()...)
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	if err := os.Chdir(home.Dir()); err != nil {
		return err
	}
	return syscall.Exec(bin, argv, os.Environ())
}
