package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/gate"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/recall"
	"github.com/zyaochen/jarvis/internal/task"
)

func cmdRecall(_ context.Context, args []string) error {
	fs := newFlags("recall")
	kind := fs.String("kind", "", "fact | profile | episode | task | playbook")
	limit := fs.Int("limit", 8, "max hits")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	query := strings.Join(fs.Args(), " ")
	hits, err := recall.Search(cfg, query, *kind, *limit)
	if err != nil {
		return err
	}
	if err := recall.Record(query, hits); err != nil {
		fmt.Fprintln(os.Stderr, "warning: recall log:", err)
	}
	if *asJSON {
		return printJSON(hits)
	}
	if len(hits) == 0 {
		fmt.Println("(nothing recalled)")
	}
	for _, h := range hits {
		note := ""
		if h.Superseded != "" {
			note = "  (superseded by " + h.Superseded + ")"
		}
		fmt.Printf("[%s %.1f] %s%s\n    %s\n    %s\n", h.Kind, h.Score, h.Title, note, h.Path, h.Snippet)
	}
	return nil
}

// InboxItem is a note left for tonight's sleep.
type InboxItem struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Task string `json:"task,omitempty"`
	Text string `json:"text"`
}

func cmdNote(_ context.Context, args []string) error {
	fs := newFlags("note")
	kind := fs.String("kind", "correction", "correction | preference | fact | idea")
	taskRef := fs.String("task", "", "related task id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	text := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if text == "" {
		return fmt.Errorf("usage: jarvis note [--kind K] [--task id] <text>")
	}
	raw, err := json.Marshal(InboxItem{At: home.Stamp(), Kind: *kind, Task: *taskRef, Text: text})
	if err != nil {
		return err
	}
	path := home.Path("state", "inbox.jsonl")
	if err := os.MkdirAll(home.Path("state"), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// cmdContext prints a short state summary; wired as a SessionStart hook so
// every director session starts knowing what is open and what waits.
func cmdContext(_ context.Context, _ []string) error {
	tasks, err := task.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	var b strings.Builder
	b.WriteString("## Jarvis state (from `jarvis context`)\n")
	open := 0
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		if !t.Pending() {
			continue
		}
		open++
		if open <= 15 {
			fmt.Fprintf(&b, "- [%s] %s — %s\n", t.Status.State, t.ID, t.Title())
		}
	}
	if open == 0 {
		b.WriteString("- no open tasks\n")
	}
	if pending, err := proposal.List("pending"); err == nil && len(pending) > 0 {
		fmt.Fprintf(&b, "- %d proposal(s) await the human (`jarvis proposal list`)\n", len(pending))
	}
	if last := lastSleep(); last != "" {
		fmt.Fprintf(&b, "- last sleep: %s (episodes/%s/SUMMARY.md)\n", last, last)
	}
	fmt.Print(b.String())
	return nil
}

func lastSleep() string {
	entries, err := os.ReadDir(home.Path("episodes"))
	if err != nil {
		return ""
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].IsDir() {
			return entries[i].Name()
		}
	}
	return ""
}

func cmdGate(_ context.Context, _ []string) error {
	if code := gate.Hook(os.Stdin, os.Stdout); code != 0 {
		return exitError(code)
	}
	return nil
}

// cmdApprove is for the human. The gate refuses it when an agent tries.
func cmdApprove(_ context.Context, args []string) error {
	fs := newFlags("approve")
	taskRef := fs.String("task", "", "task the approval belongs to")
	ttl := fs.Duration("ttl", 30*time.Minute, "how long the approval stays valid")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cmd := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if cmd == "" {
		return fmt.Errorf("usage: jarvis approve [--task id] -- '<exact command>'")
	}
	if os.Getenv("CLAUDECODE") != "" || os.Getenv("JARVIS_ROLE") != "" {
		return fmt.Errorf("refusing: approvals must come from the human, not an agent session")
	}
	s := &gate.Store{Path: home.Path("state", "approvals.json")}
	if err := s.Grant(cmd, *taskRef, *ttl); err != nil {
		return err
	}
	if *taskRef != "" {
		if _, err := task.SetState(*taskRef, task.Running, "human", "approved: "+cmd); err != nil {
			return err
		}
	}
	fmt.Printf("approved once for %s: %s\n", *ttl, cmd)
	return nil
}
