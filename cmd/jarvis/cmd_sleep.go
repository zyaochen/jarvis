package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/brief"
	"github.com/zyaochen/jarvis/internal/eval"
	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/recall"
	"github.com/zyaochen/jarvis/internal/report"
	"github.com/zyaochen/jarvis/internal/sleep"
)

func parseDay(s string) (time.Time, error) {
	if s == "" {
		return home.Now().AddDate(0, 0, -1), nil
	}
	if s == "today" {
		return home.Now(), nil
	}
	return time.ParseInLocation("2006-01-02", s, time.Local)
}

func cmdSleep(ctx context.Context, args []string) error {
	fs := newFlags("sleep")
	dateFlag := fs.String("date", "", "day to digest, YYYY-MM-DD | today (default: yesterday)")
	dry := fs.Bool("dry-run", false, "list sessions and estimate tokens; call no model")
	maxSessions := fs.Int("max-sessions", 0, "override sleep.max_sessions")
	noBrief := fs.Bool("no-brief", false, "do not send the brief")
	doctor := fs.String("skills-doctor", "auto", "auto (on the configured weekday) | on | off")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	day, err := parseDay(*dateFlag)
	if err != nil {
		return err
	}
	runDoctor := *doctor == "on" || (*doctor == "auto" && home.Now().Weekday().String() == cfg.Sleep.SkillsDoctorDay)
	fmt.Fprintf(os.Stderr, "[jarvis sleep] %s start %s\n", day.Format("2006-01-02"), home.Stamp())
	rep, err := sleep.Run(ctx, cfg, sleep.Opts{Day: day, DryRun: *dry, MaxSessions: *maxSessions, SkillsDoctor: runDoctor})
	if err != nil {
		return err
	}
	if *dry {
		fmt.Printf("%s: %d candidate sessions, %d selected, ~%d tokens for debrief (budget %d); presets %s → %s\n",
			rep.Date, rep.Candidates, rep.Selected, rep.EstTokens, cfg.Sleep.DailyTokenBudget, cfg.Sleep.DebriefPreset, cfg.Sleep.ConsolidatePreset)
		for _, line := range rep.Plan {
			fmt.Println("  " + line)
		}
		for _, f := range rep.Failures {
			fmt.Println("  note:", f)
		}
		return nil
	}
	fmt.Printf("%s: %d episodes, %d fact changes, %d proposals, %d task notes, %d tokens, $%.2f, %d problems\n",
		rep.Date, len(rep.Episodes), len(rep.Facts), len(rep.Proposals), rep.TaskNotes, rep.Tokens, rep.CostUSD, len(rep.Failures)+len(rep.FactErrors))
	if *noBrief {
		return nil
	}
	return sendBrief(ctx, cfg, rep.Date, false)
}

func sendBrief(ctx context.Context, cfg home.Config, date string, dry bool) error {
	text, err := brief.Compose(date)
	if err != nil {
		return err
	}
	path, err := brief.Save(date, text)
	if err != nil {
		return err
	}
	if cfg.Brief.UserID == "" && !dry {
		// Feishu is optional: without a recipient the brief stays a file.
		fmt.Fprintf(os.Stderr, "brief saved %s (not sent: brief.user_id is empty)\n", path)
		return nil
	}
	out, err := brief.Send(ctx, cfg, "brief-"+date, text, dry)
	if dry {
		fmt.Println(text)
		fmt.Fprintln(os.Stderr, out)
	}
	if err != nil {
		return fmt.Errorf("brief saved to %s but not sent: %w", path, err)
	}
	fmt.Fprintf(os.Stderr, "brief %s (saved %s)\n", map[bool]string{true: "dry-run", false: "sent"}[dry], path)
	return nil
}

func cmdBrief(ctx context.Context, args []string) error {
	fs := newFlags("brief")
	dateFlag := fs.String("date", "", "night to report (default: yesterday)")
	dry := fs.Bool("dry-run", false, "print the brief and the lark-cli request without sending")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	day, err := parseDay(*dateFlag)
	if err != nil {
		return err
	}
	return sendBrief(ctx, cfg, day.Format("2006-01-02"), *dry)
}

func cmdFact(_ context.Context, args []string) error {
	verb, rest, err := subcommand(args, "log | usage | revert <op-id>")
	if err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	switch verb {
	case "log":
		entries, err := memory.Log()
		if err != nil {
			return err
		}
		for _, e := range entries {
			state := ""
			if e.Reverted {
				state = " (reverted)"
			}
			fmt.Printf("%s  %-6s %s%s\n    %s\n", e.ID, e.Op, e.File, state, e.Reason)
		}
		return nil
	case "usage":
		use, since, err := recall.Usage()
		if err != nil {
			return err
		}
		files, err := filepath.Glob(filepath.Join(cfg.MemoryDir, "*.md"))
		if err != nil {
			return err
		}
		fmt.Printf("recall log since %s\n", since)
		for _, f := range files {
			if filepath.Base(f) == "MEMORY.md" {
				continue
			}
			u := use[f]
			fmt.Printf("%4d  %-10.10s  %s\n", u.Count, u.Last, filepath.Base(f))
		}
		return nil
	case "revert":
		if len(rest) != 1 {
			return fmt.Errorf("usage: jarvis fact revert <op-id>")
		}
		if err := memory.Revert(cfg.MemoryDir, rest[0]); err != nil {
			return err
		}
		fmt.Println("reverted", rest[0])
		return nil
	}
	return fmt.Errorf("unknown fact verb %q", verb)
}

func cmdProposal(_ context.Context, args []string) error {
	verb, rest, err := subcommand(args, "list | show <id> | apply <id> | reject <id> --reason R")
	if err != nil {
		return err
	}
	switch verb {
	case "list", "ls":
		fs := newFlags("proposal list")
		status := fs.String("status", "pending", "pending | applied | rejected | (empty = all)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		ps, err := proposal.List(*status)
		if err != nil {
			return err
		}
		for _, p := range ps {
			fmt.Printf("%s  %-8s %-8s %s\n", p.ID, p.Kind, p.Status, p.Title)
		}
		return nil
	case "show":
		if len(rest) != 1 {
			return fmt.Errorf("usage: jarvis proposal show <id>")
		}
		p, err := proposal.Get(rest[0])
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p.Path)
		if err != nil {
			return err
		}
		fmt.Print(string(raw))
		return nil
	case "apply":
		if len(rest) != 1 {
			return fmt.Errorf("usage: jarvis proposal apply <id>")
		}
		cfg, err := home.Load()
		if err != nil {
			return err
		}
		msg, err := proposal.Apply(rest[0], cfg.MemoryDir)
		if err != nil {
			return err
		}
		fmt.Println(msg)
		_, err = gitx.Commit(home.Dir(), []string{"proposals", "journal", "tasks", "PROFILE.md"}, "chore(proposal): apply "+rest[0])
		return err
	case "reject":
		fs := newFlags("proposal reject")
		reason := fs.String("reason", "", "why (sleep will not propose it again)")
		if len(rest) == 0 {
			return fmt.Errorf("usage: jarvis proposal reject <id> --reason R")
		}
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		return proposal.Reject(rest[0], *reason)
	}
	return fmt.Errorf("unknown proposal verb %q", verb)
}

func cmdReport(ctx context.Context, args []string) error {
	fs := newFlags("report")
	days := fs.Int("days", 7, "window")
	by := fs.String("by", "", "group by a variant key: jarvis | director | profile | playbook")
	evals := fs.Bool("include-evals", false, "count eval-* tasks too")
	send := fs.Bool("send", false, "also send to Feishu")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *by != "" {
		groups, err := report.ComputeBy(*days, *evals, *by)
		if err != nil {
			return err
		}
		fmt.Print(report.MarkdownBy(groups, *by, *days))
		return nil
	}
	m, err := report.Compute(*days, *evals)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	text := report.Markdown(m, *days)
	fmt.Print(text)
	if !*send {
		return nil
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	_, err = brief.Send(ctx, cfg, "report-"+home.Now().Format("2006-01-02"), text, false)
	return err
}

func cmdEval(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "capture":
			return evalCapture(ctx, args[1:])
		case "approve":
			if len(args) != 2 {
				return fmt.Errorf("usage: jarvis eval approve <case>")
			}
			c, err := eval.Approve(args[1])
			if err != nil {
				return err
			}
			fmt.Printf("approved %s (digest %s); it runs with jarvis eval from now on\n", c.ID, c.Digest)
			return nil
		}
	}
	fs := newFlags("eval")
	only := fs.String("case", "", "run one case id")
	preset := fs.String("preset", "cta", "director preset")
	list := fs.Bool("list", false, "list cases and exit")
	context := fs.String("director-context", "lean", "lean (as `jarvis director` starts it) | full")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *context != "lean" && *context != "full" {
		return fmt.Errorf("--director-context must be lean or full, got %q", *context)
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	if *list {
		cases, err := eval.AllCases()
		if err != nil {
			return err
		}
		for _, c := range cases {
			state := "seed"
			switch {
			case c.Draft:
				state = "DRAFT"
			case c.FromTask != "" && c.Digest != eval.Digest(c):
				state = "CHANGED"
			case c.FromTask != "":
				state = "approved"
			}
			fmt.Printf("%-24s %-8s %-8s %s\n", c.ID, state, c.Kind, c.Title)
		}
		return nil
	}
	cases, err := eval.LoadCases(*only)
	if err != nil {
		return err
	}
	var results []eval.Result
	for _, c := range cases {
		fmt.Fprintf(os.Stderr, "[eval] %s ...\n", c.ID)
		r := eval.Run(ctx, cfg, c, *preset, *context == "lean")
		fmt.Fprintf(os.Stderr, "[eval] %s pass=%v claimed=%s %.1fmin %s\n", c.ID, r.Pass, r.Claimed, r.Minutes, strings.TrimSpace(r.Error))
		results = append(results, r)
	}
	path, err := eval.Save(*preset+"-"+*context, results)
	if err != nil {
		return err
	}
	fmt.Print(eval.Summary(*preset, results))
	fmt.Println("saved", path)
	return nil
}

func evalCapture(ctx context.Context, args []string) error {
	fs := newFlags("eval capture")
	var o eval.CaptureOpts
	var setup multi
	fs.StringVar(&o.ID, "id", "", "case id (default: the task id without its date)")
	fs.Var(&setup, "setup", "setup command replacing the recorded start state (repeatable)")
	fs.BoolVar(&o.FromEmpty, "from-empty", false, "the task started from an empty workdir")
	fs.BoolVar(&o.Force, "force", false, "keep acceptance that already passes on the start state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(fs.Args()) != 1 {
		return fmt.Errorf("usage: jarvis eval capture <task> [--id ID] [--setup CMD ...] [--from-empty] [--force]")
	}
	if len(setup) > 0 {
		o.Setup = setup
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	c, err := eval.Capture(ctx, cfg, fs.Args()[0], o)
	if err != nil {
		return err
	}
	fmt.Printf("draft case %s → %s\n\nprompt:\n%s\n\nsetup:\n", c.Case.ID, c.Path, indent(c.Case.Prompt))
	for _, s := range c.Case.Setup {
		fmt.Println("  " + s)
	}
	fmt.Println("accept:")
	for _, a := range c.Case.Accept {
		fmt.Println("  " + a)
	}
	for _, w := range c.Warnings {
		fmt.Println("warning:", w)
	}
	fmt.Printf("\nReview it (the prompt is the contract's goal; rewrite it toward your original words), then in a terminal:\n  jarvis eval approve %s\n", c.Case.ID)
	return nil
}
