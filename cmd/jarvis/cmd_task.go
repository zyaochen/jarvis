package main

import (
	"context"
	"fmt"
	"github.com/zyaochen/jarvis/internal/playbook"
	"os"
	"path/filepath"
	"strings"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

func cmdTask(_ context.Context, args []string) error {
	verb, rest, err := subcommand(args, "new | list | show | set | close | worktree | land | index")
	if err != nil {
		return err
	}
	switch verb {
	case "new":
		return taskNew(rest)
	case "list", "ls":
		return taskList(rest)
	case "show", "status":
		return taskShow(rest)
	case "set":
		return taskSet(rest)
	case "close":
		return taskClose(rest)
	case "worktree":
		return taskWorktree(rest)
	case "land":
		return taskLand(rest)
	case "index":
		return task.WriteIndex()
	}
	return fmt.Errorf("unknown task verb %q", verb)
}

func taskNew(args []string) error {
	fs := newFlags("task new")
	var o task.NewOpts
	var accept multi
	fs.StringVar(&o.Title, "title", "", "one-line title (required)")
	fs.StringVar(&o.Goal, "goal", "", "what done looks like (required)")
	fs.StringVar(&o.Boundaries, "boundaries", "", "what must not change / be touched")
	fs.StringVar(&o.Kind, "kind", "other", "code | doc | research | ops | skill | other")
	fs.StringVar(&o.Gate, "gate", "G1", "G0 read-only | G1 normal | G2 high-risk | G3 irreversible")
	fs.StringVar(&o.Workdir, "workdir", "", "where workers and acceptance run (default tasks/<id>/work)")
	fs.Var(&accept, "accept", "acceptance shell command, exit 0 = pass (repeatable)")
	fs.StringVar(&o.Playbook, "playbook", "", "playbook the plan follows (scored by how this task ends)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.Playbook != "" {
		if _, err := playbook.Get(o.Playbook); err != nil {
			return err
		}
	}
	o.Slug = strings.Join(fs.Args(), " ")
	o.Accept = accept
	t, err := task.New(o)
	if err != nil {
		return err
	}
	if len(o.Accept) == 0 {
		fmt.Fprintln(os.Stderr, "warning: no --accept command; `jarvis verify` will need --llm or a contract edit")
	}
	fmt.Println(t.ID)
	fmt.Fprintf(os.Stderr, "created %s (workdir %s); write PLAN.md before dispatching\n", t.Dir, t.Workdir())
	return task.WriteIndex()
}

func taskList(args []string) error {
	fs := newFlags("task list")
	all := fs.Bool("all", false, "include closed tasks")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tasks, err := task.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	var rows []map[string]any
	for _, t := range tasks {
		if !*all && !t.Pending() {
			continue
		}
		rows = append(rows, map[string]any{"id": t.ID, "state": t.Status.State, "kind": t.Kind(), "gate": t.Gate(), "title": t.Title(), "runs": len(t.Status.Runs)})
	}
	if *asJSON {
		return printJSON(rows)
	}
	for _, r := range rows {
		fmt.Printf("%-40s %-15s %-8s %-3s %s\n", r["id"], r["state"], r["kind"], r["gate"], r["title"])
	}
	return nil
}

func taskShow(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: jarvis task show <id>")
	}
	t, err := task.Load(args[0])
	if err != nil {
		return err
	}
	contract, err := os.ReadFile(filepath.Join(t.Dir, "TASK.md"))
	if err != nil {
		return err
	}
	fmt.Printf("%s\n## STATUS\n\nstate: %s   runs: %d   verifies: %d   human interventions: %d\n", contract, t.Status.State, len(t.Status.Runs), len(t.Status.Verifies), t.Status.HumanInterventions)
	for _, r := range t.Status.Runs {
		fmt.Printf("  run #%d %-9s %s/%s %s ok=%v %ds in=%d out=%d $%.3f %s\n", r.N, r.Role, r.Preset, r.Client, r.Effort, r.OK, r.Ms/1000, r.TokensIn, r.TokensOut, r.CostUSD, r.Error)
	}
	if v := t.LastVerify(); v != nil {
		fmt.Printf("  last verify %s green=%v\n", v.At, v.Green)
		for _, c := range v.Commands {
			fmt.Printf("    exit %d  %s\n", c.Exit, c.Cmd)
		}
		if v.LLM != nil {
			fmt.Printf("    llm %s (%s): %s %v\n", v.LLM.Preset, v.LLM.Family, v.LLM.Verdict, v.LLM.Findings)
		}
	}
	for _, n := range t.Status.Notes {
		fmt.Printf("  note %s [%s] %s\n", n.At, n.By, n.Text)
	}
	return nil
}

func taskSet(args []string) error {
	fs := newFlags("task set")
	state := fs.String("state", "", "open | running | awaiting_human | ...")
	note := fs.String("note", "", "ledger note")
	by := fs.String("by", "director", "who sets it (director | human)")
	if len(args) == 0 {
		return fmt.Errorf("usage: jarvis task set <id> --state S --note N")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *state == "" && *note == "" {
		return fmt.Errorf("nothing to set: pass --state and/or --note")
	}
	var t *task.Task
	var err error
	if *state != "" {
		t, err = task.SetState(args[0], *state, *by, *note)
	} else {
		t, err = task.Update(args[0], func(t *task.Task) error {
			t.Status.Notes = append(t.Status.Notes, task.Note{At: home.Stamp(), By: *by, Text: *note})
			return nil
		})
	}
	if err != nil {
		return err
	}
	fmt.Println(t.ID, t.Status.State)
	return task.WriteIndex()
}

func taskClose(args []string) error {
	fs := newFlags("task close")
	state := fs.String("state", task.Done, "done | failed | cancelled")
	summary := fs.String("summary", "", "delivery note: artifacts, acceptance, residual risk (required)")
	if len(args) == 0 {
		return fmt.Errorf("usage: jarvis task close <id> --summary S")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	t, err := task.Close(args[0], *state, *summary)
	if err != nil {
		return err
	}
	fmt.Println(t.ID, t.Status.State)
	return task.WriteIndex()
}

func taskWorktree(args []string) error {
	fs := newFlags("task worktree")
	repo := fs.String("repo", "", "directory in the live checkout to work on (required)")
	branch := fs.String("branch", "", "existing branch to check out (default: new jarvis/<id> from the live HEAD)")
	if len(args) == 0 {
		return fmt.Errorf("usage: jarvis task worktree <id> --repo <dir> [--branch B]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *repo == "" {
		return fmt.Errorf("--repo is required")
	}
	t, err := task.AddWorktree(args[0], *repo, *branch)
	if err != nil {
		return err
	}
	w := t.Status.Worktree
	fmt.Println(t.Workdir())
	fmt.Fprintf(os.Stderr, "workers now run in %s on %s; the live repo is untouched until the human runs `jarvis task land %s` (lands on %s)\n", t.Workdir(), w.Branch, t.ID, w.Base)
	return nil
}

func taskLand(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: jarvis task land <id>")
	}
	t, err := task.Land(args[0])
	if err != nil {
		return err
	}
	fmt.Println(t.ID, t.Status.State, t.Status.Worktree.Landed)
	return task.WriteIndex()
}
