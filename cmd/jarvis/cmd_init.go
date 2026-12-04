package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/zyaochen/jarvis"
	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
)

func cmdInit(_ context.Context, args []string) error {
	fs := newFlags("init")
	printDirector := fs.Bool("print-director", false, "print the built-in director CLAUDE.md and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *printDirector {
		_, err := os.Stdout.Write(jarvis.Director)
		return err
	}
	for _, d := range []string{"tasks", "episodes", "proposals", "journal/facts", "archive", "schedules", "playbooks", "state/logs", "evals/cases", "evals/results"} {
		if err := os.MkdirAll(home.Path(d), 0o755); err != nil {
			return err
		}
	}
	cfg := home.Default()
	if id := larkOpenID(); id != "" {
		cfg.Brief.UserID = id
	}
	steps := []struct {
		path string
		data func() ([]byte, error)
	}{
		{home.Path("CLAUDE.md"), func() ([]byte, error) { return jarvis.Director, nil }},
		{home.Path(".gitignore"), func() ([]byte, error) { return []byte(homeIgnore), nil }},
		{home.Path("jarvis.json"), func() ([]byte, error) { return json.MarshalIndent(cfg, "", "  ") }},
		{home.Path("PROFILE.md"), func() ([]byte, error) { return []byte(profileSeed), nil }},
		{home.Path(".claude", "settings.json"), projectSettings},
		{home.Path(".claude", "settings.local.json"), localSettings},
		// A nested module keeps Go code that workers write under tasks/ out of
		// the jarvis module (and out of its go test ./...).
		{home.Path("tasks", "go.mod"), func() ([]byte, error) { return []byte("module jarvis-tasks\n\ngo 1.22\n"), nil }},
	}
	for _, s := range steps {
		if _, err := os.Stat(s.path); err == nil {
			fmt.Println("keep   ", s.path)
			continue
		}
		data, err := s.data()
		if err != nil {
			return err
		}
		if err := home.WriteFile(s.path, append(bytes.TrimRight(data, "\n"), '\n')); err != nil {
			return err
		}
		fmt.Println("create ", s.path)
	}
	if err := seedEvals(); err != nil {
		return err
	}
	if err := initRepo(); err != nil {
		return err
	}
	if cfg.Brief.UserID == "" {
		fmt.Println("note: no lark-cli user found; morning briefs are saved under episodes/ but not sent (set brief.user_id to send them)")
	}
	return nil
}

// homeIgnore keeps runtime state and raw transcripts out of the home's git
// history; tasks, episodes, proposals and the fact journal are committed.
const homeIgnore = `# runtime state: logs, processed sessions, sleep scratch, gate log, worktrees
state/
# raw worker event streams can echo secrets; the parsed run summaries are kept
tasks/*/runs/*.jsonl
tasks/*/.lock
# start-state snapshots; captured eval cases copy theirs into evals/fixtures
tasks/*/start.tgz
# eval tasks and their scratch workdirs
tasks/eval-*/
.claude/settings.local.json
*.tmp
`

// seedEvals copies the built-in eval cases and fixtures into the home,
// keeping any file that is already there.
func seedEvals() error {
	return fs.WalkDir(jarvis.Evals, "evals", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		dst := home.Path(filepath.FromSlash(path))
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		data, err := jarvis.Evals.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Println("create ", dst)
		return home.WriteFile(dst, data)
	})
}

// initRepo makes the home a git repository: every fact change, proposal
// decision and brief is committed there, so the history is reviewable.
func initRepo() error {
	if _, err := gitx.Run(home.Dir(), "rev-parse", "--is-inside-work-tree"); err == nil {
		return nil
	}
	if out, err := gitx.Run(home.Dir(), "init", "-q"); err != nil {
		return fmt.Errorf("git init %s: %v: %s", home.Dir(), err, out)
	}
	fmt.Println("git init", home.Dir())
	return nil
}

func larkOpenID() string {
	out, err := exec.Command("lark-cli", "auth", "status").Output()
	if err != nil {
		return ""
	}
	var st struct {
		Identities struct {
			User struct {
				OpenID string `json:"openId"`
			} `json:"user"`
		} `json:"identities"`
	}
	if json.Unmarshal(out, &st) != nil {
		return ""
	}
	return st.Identities.User.OpenID
}

const profileSeed = `# PROFILE — 我对用户的理解

> 基线规则在 ~/.claude/CLAUDE.md 与 ~/.claude/rules/（每个会话自动加载）。
> 本文件只记夜间整理学到、且经用户批准的增量（jarvis proposal apply）。直接编辑也可以。

## 沟通与交付

## 质量门槛

## 领域与项目

## 边界
`

func projectSettings() ([]byte, error) {
	bin := selfPath()
	s := map[string]any{
		"effortLevel": "high",
		"permissions": map[string]any{
			"allow": []string{"Bash(jarvis:*)", "Bash(" + bin + ":*)", "Bash(git status:*)", "Bash(git diff:*)", "Bash(git log:*)", "Bash(ls:*)",
				// read-only looks, so a headless director (Feishu, eval) can check state itself
				"Bash(ps:*)", "Bash(pgrep:*)", "Bash(cat:*)", "Bash(head:*)", "Bash(tail:*)", "Bash(wc:*)", "Bash(jq:*)", "Bash(date:*)", "Read", "Glob", "Grep", "Edit(/tasks/**)", "Write(/tasks/**)"},
		},
		"hooks": map[string]any{
			"PreToolUse":   []any{map[string]any{"matcher": "Bash|Write|Edit|MultiEdit|NotebookEdit", "hooks": []any{map[string]any{"type": "command", "command": bin + " gate"}}}},
			"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": bin + " context"}}}},
		},
	}
	return json.MarshalIndent(s, "", "  ")
}

// localSettings shares the global auto-memory with director sessions, so
// what Jarvis learns is visible to every other Claude Code session too.
func localSettings() ([]byte, error) {
	return json.MarshalIndent(map[string]any{"autoMemoryDirectory": home.Default().MemoryDir}, "", "  ")
}

type check struct {
	name string
	ok   bool
	note string
}

func cmdDoctor(ctx context.Context, _ []string) error {
	var checks []check
	cfg, err := home.Load()
	checks = append(checks, check{"jarvis.json", err == nil, errString(err)})
	if err != nil {
		return printChecks(checks)
	}
	presets, perr := exec.CommandContext(ctx, "llm-relay", "presets").Output()
	checks = append(checks, check{"llm-relay presets", perr == nil, errString(perr)})
	for name, p := range cfg.Presets {
		bin := map[string]string{"claude": "claude", "codex": "codex", "cursor": "cursor-agent"}[p.Client]
		_, lerr := exec.LookPath(bin)
		ok := lerr == nil && (p.Client == "cursor" || strings.Contains(string(presets), name))
		checks = append(checks, check{"preset " + name, ok, fmt.Sprintf("%s/%s/%s", p.Client, p.Family, p.Tier)})
	}
	_, merr := os.Stat(filepath.Join(cfg.MemoryDir, "MEMORY.md"))
	checks = append(checks, check{"memory dir", merr == nil, cfg.MemoryDir})
	// The brief is optional: without a recipient it is only saved locally.
	recipient := cfg.Brief.UserID
	if recipient == "" {
		recipient = "(empty: briefs are saved, not sent)"
	}
	checks = append(checks, check{"brief.user_id", true, recipient})
	_, gerr := gitx.Run(home.Dir(), "rev-parse", "--is-inside-work-tree")
	checks = append(checks, check{"home is a git repo", gerr == nil, home.Dir()})
	// An edited CLAUDE.md is fine; a stale one misses rules a newer binary relies on.
	director, derr := os.ReadFile(home.Path("CLAUDE.md"))
	note := "same as built-in"
	if derr != nil {
		note = derr.Error()
	} else if !bytes.Equal(bytes.TrimSpace(director), bytes.TrimSpace(jarvis.Director)) {
		note = "differs from built-in (your edits, or an older copy; compare with: jarvis init --print-director)"
	}
	checks = append(checks, check{"director CLAUDE.md", derr == nil, note})
	_, serr := os.Stat(home.Path(".claude", "settings.json"))
	checks = append(checks, check{"director settings", serr == nil, home.Path(".claude", "settings.json")})
	for _, j := range jobs(cfg) {
		lerr := exec.CommandContext(ctx, "launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), j.label)).Run()
		checks = append(checks, check{"launchd " + j.command, lerr == nil, j.label})
	}
	_, jerr := exec.LookPath("jarvis")
	checks = append(checks, check{"jarvis on PATH", jerr == nil, selfPath()})
	return printChecks(checks)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func printChecks(checks []check) error {
	bad := 0
	for _, c := range checks {
		mark := "ok  "
		if !c.ok {
			mark, bad = "FAIL", bad+1
		}
		fmt.Printf("%s  %-20s %s\n", mark, c.name, c.note)
	}
	if bad > 0 {
		return exitError(1)
	}
	return nil
}

// plistTmpl renders the launchd jobs: the nightly sleep (calendar) and the
// tick (interval). Feishu is reached only through weaverbird, so Jarvis runs
// no listener of its own. AbandonProcessGroup lets a director started by a
// tick keep running after the tick exits.
var plistTmpl = template.Must(template.New("plist").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>{{.Label}}</string>
  <key>ProgramArguments</key>
  <array><string>{{.Bin}}</string><string>{{.Command}}</string></array>
{{- if .Interval}}
  <key>StartInterval</key><integer>{{.Interval}}</integer>
  <key>AbandonProcessGroup</key><true/>
{{- else}}
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>{{.Hour}}</integer><key>Minute</key><integer>{{.Minute}}</integer></dict>
{{- end}}
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>{{.Path}}</string>
    <key>HOME</key><string>{{.Home}}</string>
    <key>JARVIS_HOME</key><string>{{.JarvisHome}}</string>
  </dict>
  <key>StandardOutPath</key><string>{{.Log}}</string>
  <key>StandardErrorPath</key><string>{{.Log}}</string>
  <key>LowPriorityIO</key><true/>
  <key>Nice</key><integer>10</integer>
</dict>
</plist>
`))

type job struct {
	label, command string
	interval       int // seconds; 0 = daily at --hour:--minute
}

// jobs are the launchd jobs; labels come from jarvis.json.
func jobs(cfg home.Config) []job {
	return []job{{cfg.LaunchdLabel, "sleep", 0}, {cfg.Tick.LaunchdLabel, "tick", max(1, cfg.Tick.IntervalMin) * 60}}
}

func cmdLaunchd(ctx context.Context, args []string) error {
	verb, rest, err := subcommand(args, "install | status | print")
	if err != nil {
		return err
	}
	fs := newFlags("launchd " + verb)
	hour := fs.Int("hour", 2, "sleep: local hour")
	minute := fs.Int("minute", 37, "sleep: minute")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	switch verb {
	case "status", "print", "install":
	default:
		return fmt.Errorf("unknown launchd verb %q", verb)
	}
	cfg, err := home.Load()
	if err != nil {
		return err
	}
	for _, j := range jobs(cfg) {
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), j.label)
		if verb == "status" {
			out, err := exec.CommandContext(ctx, "launchctl", "print", target).CombinedOutput()
			fmt.Print(string(out))
			if err != nil {
				return err
			}
			continue
		}
		var buf bytes.Buffer
		err = plistTmpl.Execute(&buf, map[string]any{
			"Label": j.label, "Bin": selfPath(), "Command": j.command, "Hour": *hour, "Minute": *minute, "Interval": j.interval,
			"Path": strings.Join([]string{filepath.Dir(selfPath()), filepath.Join(userHome, ".local/bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":"),
			"Home": userHome, "JarvisHome": home.Dir(), "Log": home.Path("state", "logs", j.command+".log"),
		})
		if err != nil {
			return err
		}
		if verb == "print" {
			fmt.Print(buf.String())
			continue
		}
		plistPath := filepath.Join(userHome, "Library", "LaunchAgents", j.label+".plist")
		if err := installPlist(ctx, plistPath, target, buf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

func installPlist(ctx context.Context, path, target string, data []byte) error {
	if err := home.WriteFile(path, data); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if exec.CommandContext(ctx, "launchctl", "print", target).Run() == nil {
		if out, err := exec.CommandContext(ctx, "launchctl", "bootout", target).CombinedOutput(); err != nil {
			return fmt.Errorf("launchctl bootout: %v: %s", err, out)
		}
		// bootout returns before the job is gone; bootstrapping right away
		// fails with EIO (seen with llm-relay), so wait for it to disappear.
		for i := 0; i < 50 && exec.CommandContext(ctx, "launchctl", "print", target).Run() == nil; i++ {
			time.Sleep(200 * time.Millisecond)
		}
	}
	var out []byte
	var err error
	for i := 0; i < 5; i++ {
		if out, err = exec.CommandContext(ctx, "launchctl", "bootstrap", domain, path).CombinedOutput(); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, out)
	}
	if exec.CommandContext(ctx, "launchctl", "print", target).Run() != nil {
		return errors.New("job not loaded after bootstrap; check `launchctl print " + target + "`")
	}
	fmt.Println("installed", path)
	return nil
}
