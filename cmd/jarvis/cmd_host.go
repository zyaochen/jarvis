package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/remote"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

func hostFor(cfg home.Config, name string) (home.Host, error) {
	h, ok := cfg.Hosts[name]
	if !ok {
		var names []string
		for n := range cfg.Hosts {
			names = append(names, n)
		}
		sort.Strings(names)
		return home.Host{}, fmt.Errorf("unknown host %q (jarvis.json hosts: %v)", name, names)
	}
	if h.SSH == "" || h.Root == "" {
		return home.Host{}, fmt.Errorf("host %q needs both ssh and root in jarvis.json", name)
	}
	return h, nil
}

// runRemote runs one task worker on a host: the workdir is pushed, the
// worker runs there with the gate hook of the remote jarvis, and the result
// is pulled back over the local workdir even when the run failed.
func runRemote(ctx context.Context, cfg home.Config, s runner.Spec, ref, name string) (runner.Result, error) {
	h, err := hostFor(cfg, name)
	if err != nil {
		return runner.Result{}, err
	}
	if ref == "" || s.Cwd != "" {
		return runner.Result{}, errors.New("--host needs --task and no --cwd: the task workdir is what gets synced")
	}
	t, err := task.Load(ref)
	if err != nil {
		return runner.Result{}, err
	}
	if t.Kind() == "skill" {
		return runner.Result{}, errors.New("skill tasks run locally, in their worktree")
	}
	contract, err := os.ReadFile(filepath.Join(t.Dir, "TASK.md"))
	if err != nil {
		return runner.Result{}, err
	}
	wd := t.Workdir()
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return runner.Result{}, err
	}
	dir, err := remote.Push(ctx, h, t.ID, wd)
	if err != nil {
		return runner.Result{}, fmt.Errorf("push to %s: %w", name, err)
	}
	_, n, err := task.ReserveRun(t.ID)
	if err != nil {
		return runner.Result{}, err
	}
	s.Remote, s.RemoteDir = &h, dir
	s.Cwd = os.TempDir() // local side of ssh; the worker's cwd is RemoteDir
	s.Settings = gateSettings("jarvis")
	s.OutDir, s.Name = filepath.Join(t.Dir, "runs"), fmt.Sprintf("%d-%s", n, s.Role)
	s.Prompt += fmt.Sprintf("\n\n---\n任务 %s 的契约如下（目标、边界、验收命令）。工作目录：%s（远程主机 %s）。\n\n%s\n\n"+
		"结束时用中文简述：做了什么、产物路径、你自己跑过的检查及结果、未解决的问题。不要声称未验证的事情已完成。",
		t.ID, dir, name, contract)
	res, runErr := runner.Run(ctx, cfg, s)
	pullErr := remote.Pull(context.WithoutCancel(ctx), h, dir, wd)
	if pullErr != nil {
		pullErr = fmt.Errorf("pull from %s (the result is still in %s:%s): %w", name, h.SSH, dir, pullErr)
	}
	if runErr != nil {
		return res, errors.Join(runErr, pullErr)
	}
	return res, errors.Join(task.AddRun(t.ID, runner.Record(n, res)), pullErr)
}

func cmdHost(ctx context.Context, args []string) error {
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" {
		names := make([]string, 0, len(cfg.Hosts))
		for n := range cfg.Hosts {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("%-12s ssh=%s root=%s\n", n, cfg.Hosts[n].SSH, cfg.Hosts[n].Root)
		}
		if len(names) == 0 {
			fmt.Println("no hosts; add them under \"hosts\" in jarvis.json")
		}
		return nil
	}
	if args[0] != "check" || len(args) != 2 {
		return fmt.Errorf("usage: jarvis host [list] | jarvis host check <name>")
	}
	h, err := hostFor(cfg, args[1])
	if err != nil {
		return err
	}
	problems := remote.Check(ctx, h)
	if len(problems) == 0 {
		fmt.Printf("%s ok: ssh, llm-relay, jarvis gate, %s writable\n", args[1], h.Root)
		return nil
	}
	for _, p := range problems {
		fmt.Println("FAIL", p)
	}
	fmt.Println("hint: ssh must work without prompts (keys or a valid Kerberos ticket); install llm-relay and jarvis on the host's PATH")
	return exitError(1)
}
