package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zyaochen/jarvis/internal/brief"
	"github.com/zyaochen/jarvis/internal/director"
	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/schedule"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/tick"
)

func cmdSchedule(ctx context.Context, args []string) error {
	verb, rest, err := subcommand(args, "add | list | run <name> | enable <name> | disable <name> | rm <name>")
	if err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	switch verb {
	case "add":
		return scheduleAdd(rest)
	case "list", "ls":
		return scheduleList()
	}
	if len(rest) != 1 {
		return fmt.Errorf("usage: jarvis schedule %s <name>", verb)
	}
	name := rest[0]
	switch verb {
	case "run":
		res, evs, err := tick.FireNow(ctx, cfg, name, home.Now(), tickDeps(cfg))
		if err != nil {
			return err
		}
		for _, e := range evs {
			fmt.Println(e.Text)
		}
		for _, id := range res.Started {
			fmt.Printf("started director on %s (log: %s)\n", id, dispatchLog(id))
		}
		if len(evs)+len(res.Started) == 0 {
			fmt.Println("ran; nothing changed")
		}
		return nil
	case "enable", "disable":
		if err := schedule.SetEnabled(name, verb == "enable"); err != nil {
			return err
		}
	case "rm", "remove":
		if err := schedule.Remove(name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown schedule verb %q", verb)
	}
	_, err = gitx.Commit(home.Dir(), []string{"schedules"}, "chore(schedule): "+verb+" "+name)
	return err
}

func scheduleAdd(args []string) error {
	fs := newFlags("schedule add")
	cron := fs.String("cron", "", `5-field cron in local time, e.g. "0 9 * * 1" (Mondays 09:00)`)
	every := fs.String("every", "", "fixed interval instead of cron, e.g. 30m, 6h")
	check := fs.String("check", "", "shell command; exit 0 = healthy. Alone: notify on change. With a prompt: also hand failures to the director")
	var s schedule.Schedule
	fs.StringVar(&s.Title, "title", "", "short title (task titles get the date appended)")
	fs.StringVar(&s.Kind, "kind", "", "code | doc | research | ops | skill")
	fs.StringVar(&s.Gate, "gate", "", "G0..G3 (default G1)")
	fs.StringVar(&s.Preset, "preset", "", "director preset (default tick.preset)")
	fs.StringVar(&s.Workdir, "workdir", "", "existing directory to work in (and to run --check in)")
	var accept multi
	fs.Var(&accept, "accept", "acceptance command for each run's task (repeatable; required for prompt-only schedules)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return fmt.Errorf("usage: jarvis schedule add <name> (--cron C | --every D) [--check CMD] [--accept CMD ...] -- \"<prompt>\"")
	}
	spec, err := schedule.ParseSpec(*cron, *every)
	if err != nil {
		return err
	}
	s.Name, s.Spec, s.Check, s.Accept = rest[0], spec, *check, accept
	s.Prompt = strings.TrimSpace(strings.Join(rest[1:], " "))
	path, err := schedule.Add(s)
	if err != nil {
		return err
	}
	fmt.Printf("added %s (%s); next: %s\n", path, spec, spec.Next(home.Now()).Format("2006-01-02 15:04"))
	_, err = gitx.Commit(home.Dir(), []string{"schedules"}, "chore(schedule): add "+s.Name)
	return err
}

func scheduleList() error {
	all, err := schedule.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	states, serr := schedule.LoadState()
	if serr != nil {
		return serr
	}
	if len(all) == 0 {
		fmt.Println("(no schedules; add one with `jarvis schedule add`)")
	}
	now := home.Now()
	for _, s := range all {
		st := states[s.Name]
		on := "on "
		if !s.Enabled {
			on = "off"
		}
		what := "prompt"
		if s.Check != "" {
			what = "check"
			if s.Prompt != "" {
				what = "check+prompt"
			}
		}
		last := "never"
		if st.LastFire != "" {
			last = st.LastFire
			if st.LastExit != nil {
				last += fmt.Sprintf(" exit=%d", *st.LastExit)
			}
			if st.LastTask != "" {
				last += " task=" + st.LastTask
			}
		}
		if st.LastNote != "" && st.LastNote != "started" {
			last += " (" + st.LastNote + ")"
		}
		fmt.Printf("%s %-20s %-14s %-12s next %s  last %s\n    %s\n", on, s.Name, s.Spec, what,
			s.Spec.Next(now).Format("01-02 15:04"), last, s.Title)
	}
	return nil
}

func cmdTick(ctx context.Context, args []string) error {
	fs := newFlags("tick")
	dry := fs.Bool("dry-run", false, "show what is due and what would be said; run nothing, send nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	res, err := tick.Run(ctx, cfg, home.Now(), *dry, tickDeps(cfg))
	if err != nil {
		return err
	}
	fmt.Printf("%s tick: due %v, started %v, new notices %d, delivered %d (sent=%v quiet=%v)\n",
		home.Stamp(), res.Fired, res.Started, len(res.New), res.Delivered, res.Sent, res.Quiet)
	for _, p := range res.Problems {
		fmt.Println("problem:", p)
	}
	if len(res.Problems) > 0 {
		return exitError(1)
	}
	return nil
}

func tickDeps(cfg home.Config) tick.Deps {
	return tick.Deps{
		Dispatch: spawnDispatch,
		Notify: func(ctx context.Context, key, text string) (bool, error) {
			return brief.Notify(ctx, cfg, key, text)
		},
	}
}

func dispatchLog(id string) string { return home.Path("state", "logs", "dispatch", id+".log") }

// spawnDispatch starts `jarvis dispatch` in its own session, so the director
// outlives the tick that started it.
func spawnDispatch(id, why, preset string) error {
	log := dispatchLog(id)
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(selfPath(), "dispatch", id, "--why", why, "--preset", preset)
	cmd.Dir = home.Dir()
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := writePid(id, cmd.Process.Pid); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func writePid(id string, pid int) error {
	return home.WriteFile(filepath.Join(tick.PidDir(), id+".pid"), []byte(fmt.Sprint(pid)))
}

// cmdDispatch runs a headless director on an existing task and makes sure
// the task does not end the session silently half-done.
func cmdDispatch(ctx context.Context, args []string) error {
	fs := newFlags("dispatch")
	preset := fs.String("preset", "", "director preset (default tick.preset)")
	why := fs.String("why", "这是从终端交给后台总管的任务", "first words of the director prompt: who started it")
	ctxMode := fs.String("context", "lean", "lean | full")
	bg := fs.Bool("bg", false, "start in the background and return; the tick reports how it ends")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(fs.Args()) != 1 {
		return fmt.Errorf("usage: jarvis dispatch <task> [--preset P] [--bg]")
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	if *preset == "" {
		*preset = cfg.Tick.Preset
	}
	t, err := task.Load(fs.Args()[0])
	if err != nil {
		return err
	}
	if !t.IsOpen() {
		return fmt.Errorf("task %s is %s", t.ID, t.Status.State)
	}
	if *bg {
		if err := spawnDispatch(t.ID, *why, *preset); err != nil {
			return err
		}
		fmt.Printf("started director on %s in the background (log: %s)\n", t.ID, dispatchLog(t.ID))
		return nil
	}
	if err := writePid(t.ID, os.Getpid()); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(tick.PidDir(), t.ID+".pid")) //nolint:errcheck // tick drops dead pids anyway
	fmt.Printf("%s dispatch %s preset=%s\n", home.Stamp(), t.ID, *preset)
	res, err := director.Run(ctx, cfg, t, director.Opts{Preset: *preset, Lean: *ctxMode != "full", Record: true,
		Timeout: time.Duration(cfg.RunTimeoutMin) * time.Minute, Why: *why})
	if err != nil {
		res.Error = strings.TrimSpace(res.Error + " " + err.Error())
	}
	fmt.Printf("%s director ok=%v tokens=%d $%.2f %s\n%s\n", home.Stamp(), res.OK, res.Tokens(), res.CostUSD, res.Error, res.Text)
	after, lerr := task.Load(t.ID)
	if lerr != nil {
		return lerr
	}
	if after.IsOpen() && after.Status.State != task.AwaitingHuman {
		note := fmt.Sprintf("后台总管结束但任务没有收尾（state=%s ok=%v %s）：%s", after.Status.State, res.OK, res.Error, oneLineText(res.Text, 200))
		if _, err := task.SetState(t.ID, task.AwaitingHuman, "dispatch", note); err != nil {
			return err
		}
	}
	if !res.OK {
		return exitError(1)
	}
	return nil
}

func oneLineText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
