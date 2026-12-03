// Command jarvis is the deterministic plumbing behind the Jarvis director:
// task ledger, worker launches, verification, recall, gates and the nightly
// sleep that consolidates what happened during the day.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
)

const version = "0.1.0"

type command struct {
	summary string
	run     func(ctx context.Context, args []string) error
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"init":     {"create the home layout, config and Claude settings (idempotent)", cmdInit},
		"director": {"start the director: an interactive, lean Claude Code session in the Jarvis home", cmdDirector},
		"doctor":   {"check clients, presets, memory dir, Feishu identity and launchd", cmdDoctor},
		"task":     {"new | list | show | set | close | index", cmdTask},
		"run":      {"launch one worker: --task --role --preset --effort -- \"prompt\"", cmdRun},
		"critic":   {"cheap pre-check of a result (0-10) before paying for review or an LLM verifier", cmdCritic},
		"verify":   {"run acceptance commands (+ --llm <preset> independent verifier)", cmdVerify},
		"recall":   {"search facts, profile, episodes and tasks", cmdRecall},
		"note":     {"leave a note for tonight's sleep (correction, preference, fact)", cmdNote},
		"context":  {"print open work for a SessionStart hook", cmdContext},
		"gate":     {"PreToolUse hook: block G3 and self-modification", cmdGate},
		"approve":  {"(human) one-time approval: jarvis approve [--task id] -- '<command>'", cmdApprove},
		"sleep":    {"nightly consolidation: debrief, consolidate, facts, proposals, brief", cmdSleep},
		"brief":    {"compose / send the morning brief", cmdBrief},
		"fact":     {"log | revert <op-id>: audit and undo memory changes made by sleep", cmdFact},
		"playbook": {"list | show: what worked before, distilled nightly from green tasks", cmdPlaybook},
		"proposal": {"list | show | apply | reject: profile and skill proposals", cmdProposal},
		"board":    {"read-only local web page: waiting, running, schedules, cost (127.0.0.1:7878)", cmdBoard},
		"host":     {"remote worker hosts: list | check <name> (use with jarvis run --host)", cmdHost},
		"report":   {"metrics over recent tasks (first-pass green, interventions, cost)", cmdReport},
		"eval":     {"run the held-out task set end to end", cmdEval},
		"schedule": {"add | list | run | enable | disable | rm: recurring prompts and checks", cmdSchedule},
		"tick":     {"every few minutes (launchd): fire due schedules, send notices on change", cmdTick},
		"dispatch": {"run a headless director on an open task (what schedules use)", cmdDispatch},
		"launchd":  {"install | status: the nightly sleep and the tick jobs", cmdLaunchd},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		usage()
		return
	}
	if os.Args[1] == "version" || os.Args[1] == "--version" {
		fmt.Println("jarvis", version)
		return
	}
	c, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "jarvis: unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err := c.run(ctx, os.Args[2:]); err != nil {
		var ex exitError
		if errors.As(err, &ex) {
			os.Exit(int(ex))
		}
		fmt.Fprintln(os.Stderr, "jarvis:", err)
		os.Exit(1)
	}
}

// exitError ends the process with a code after output was already written.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func usage() {
	fmt.Fprintf(os.Stderr, "jarvis %s — personal task director plumbing\n\nUsage: jarvis <command> [flags]\n\n", version)
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(os.Stderr, "  %-9s %s\n", n, commands[n].summary)
	}
}

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ", ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// flagSet lets flags and positional arguments interleave
// (`jarvis task new my-slug --title ...`); everything after `--` is positional.
type flagSet struct {
	*flag.FlagSet
	rest []string
}

func newFlags(name string) *flagSet {
	return &flagSet{FlagSet: flag.NewFlagSet("jarvis "+name, flag.ContinueOnError)}
}

func (f *flagSet) Parse(args []string) error {
	var tail []string
	for i, a := range args {
		if a == "--" {
			tail = append(tail, args[i+1:]...)
			args = args[:i]
			break
		}
	}
	var pos []string
	for {
		if err := f.FlagSet.Parse(args); err != nil {
			return err
		}
		args = f.FlagSet.Args()
		if len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	f.rest = append(pos, tail...)
	return nil
}

func (f *flagSet) Args() []string { return f.rest }

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func subcommand(args []string, verbs string) (string, []string, error) {
	if len(args) == 0 {
		return "", nil, fmt.Errorf("missing subcommand: %s", verbs)
	}
	return args[0], args[1:], nil
}
