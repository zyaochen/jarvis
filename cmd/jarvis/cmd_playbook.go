package main

import (
	"context"
	"fmt"
	"os"

	"github.com/zyaochen/jarvis/internal/playbook"
	"github.com/zyaochen/jarvis/internal/task"
)

func cmdPlaybook(_ context.Context, args []string) error {
	verb, rest, err := subcommand(args, "list | show <name>")
	if err != nil {
		return err
	}
	tasks, terr := task.List()
	if terr != nil {
		fmt.Fprintln(os.Stderr, "warning:", terr)
	}
	scores := playbook.Score(tasks)
	switch verb {
	case "list", "ls":
		pbs, err := playbook.List()
		if err != nil {
			return err
		}
		if len(pbs) == 0 {
			fmt.Println("(no playbooks yet: the nightly sleep distills them from tasks that went green after more than one step)")
		}
		for _, p := range pbs {
			s := scores[p.Name]
			promoted := ""
			if p.Promoted != "" {
				promoted = " → skill proposal " + p.Promoted
			}
			fmt.Printf("%-28s used %d, done %d, failed %d%s\n    %s — %s\n", p.Name, s.Uses, s.Wins, s.Fails, promoted, p.Title, p.When)
		}
		return nil
	case "show":
		if len(rest) != 1 {
			return fmt.Errorf("usage: jarvis playbook show <name>")
		}
		p, err := playbook.Get(rest[0])
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p.Path)
		if err != nil {
			return err
		}
		s := scores[p.Name]
		fmt.Printf("%s\n<!-- used %d, done %d, failed %d, open %d: %v -->\n", raw, s.Uses, s.Wins, s.Fails, s.Open, s.Tasks)
		return nil
	}
	return fmt.Errorf("unknown playbook verb %q", verb)
}
