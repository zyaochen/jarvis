package gate

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/task"
)

func bash(cmd string) Input {
	return Input{ToolName: "Bash", ToolInput: map[string]any{"command": cmd}}
}

func TestEvaluateBash(t *testing.T) {
	h := t.TempDir()
	t.Setenv("JARVIS_HOME", h)
	// A machine-specific rule added in jarvis.json.
	if err := os.WriteFile(filepath.Join(h, "jarvis.json"), []byte(`{"gate":{"extra_g3":["\\bplatctl\\b[^|;&]*\\s--yes\\b"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		cmd   string
		level string // "" = allowed
	}{
		{"go test ./...", ""},
		{"git status && git diff", ""},
		{"git commit -m 'x'", ""},
		{"rm -f build/out.txt", ""},
		{"lark-cli im +messages-send --dry-run --text hi", ""},
		{"git push origin main", "G3"},
		{"cd repo && git push", "G3"},
		{"rm -rf /tmp/x", "G3"},
		{"rm -r dir", "G3"},
		{"kubectl delete pod x", "G3"},
		{"platctl config publish --yes", "G3"},
		{"platctl config publish --dry-run", ""},
		{"lark-cli docs +update --doc x --yes", "G3"},
		{"launchctl kickstart -k gui/501/local.llm-relay", "G3"},
		{"llm-relay restart", "G3"},
		{"sqlite3 db 'DROP TABLE t'", "G3"},
		{"sudo ls", "G3"},
		{"jarvis approve -- 'git push'", "self"},
		{"jarvis proposal apply 2026-11-26-01", "self"},
		{"echo '{}' > tasks/x/STATUS.json", "self"},
		{"sed -i '' 's/accept/x/' tasks/x/TASK.md", "self"},
		{"cat tasks/x/TASK.md", ""},
		{"jarvis eval approve csv-agg", "self"},
		{"jarvis eval capture 20261201-csv-agg", ""},
		{"echo '{}' > evals/cases/csv-agg.json", "self"},
		{"sed -i '' s/a/b/ evals/captured/csv-agg.json", "self"},
		{"cat evals/cases/csv-agg.json", ""},
	}
	for _, c := range cases {
		d, err := Evaluate(bash(c.cmd), nil)
		if err != nil {
			t.Fatalf("%q: %v", c.cmd, err)
		}
		if d.Level != c.level || d.Deny != (c.level != "") {
			t.Errorf("%q: got deny=%v level=%q, want level %q", c.cmd, d.Deny, d.Level, c.level)
		}
	}
}

func TestProtectedWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JARVIS_HOME", home)
	for path, deny := range map[string]bool{
		filepath.Join(home, ".claude", "settings.json"):      true,
		filepath.Join(home, "state", "approvals.json"):       true,
		filepath.Join(home, "tasks", "x", "PLAN.md"):         false,
		filepath.Join(home, "tasks", "x", "TASK.md"):         true,
		filepath.Join(home, "tasks", "x", "STATUS.json"):     true,
		filepath.Join(home, "tasks", "x", "work", "TASK.md"): false,
		filepath.Join(home, "jarvis.json"):                   true,
		filepath.Join(home, "evals", "cases", "x.json"):      true,
		filepath.Join(home, "evals", "fixtures", "x", "a"):   true,
		filepath.Join(home, "evals", "captured", "x.json"):   true,
		filepath.Join(home, "evals", "results", "x.json"):    false,
		"/tmp/somewhere/file.go":                             false,
	} {
		d, err := Evaluate(Input{ToolName: "Edit", ToolInput: map[string]any{"file_path": path}}, nil)
		if err != nil || d.Deny != deny {
			t.Errorf("%s: deny=%v err=%v, want deny=%v", path, d.Deny, err, deny)
		}
	}
}

func TestApprovalIsOneTimeAndExact(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	s := &Store{Path: filepath.Join(t.TempDir(), "approvals.json")}
	if err := s.Grant("git push origin feat/x", "t1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if d, _ := Evaluate(bash("git push origin main"), s); !d.Deny {
		t.Fatal("approval for one command must not cover another")
	}
	if d, _ := Evaluate(bash("git push origin feat/x"), s); d.Deny {
		t.Fatal("approved command was denied")
	}
	if d, _ := Evaluate(bash("git push origin feat/x"), s); !d.Deny {
		t.Fatal("approval must be single use")
	}
}

func TestApprovalExpires(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "approvals.json")}
	if err := s.Grant("git push", "", -time.Second); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Consume("git push"); err != nil || ok {
		t.Fatalf("expired approval consumed: ok=%v err=%v", ok, err)
	}
}

func TestHookOutput(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	var out bytes.Buffer
	code := Hook(strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"git push"}}`), &out)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var resp struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
			Reason             string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.HookSpecificOutput.PermissionDecision != "deny" || !strings.Contains(resp.HookSpecificOutput.Reason, "jarvis approve") {
		t.Fatalf("unexpected hook output: %s", out.String())
	}
	if code := Hook(strings.NewReader("not json"), &out); code != 2 {
		t.Fatalf("bad input must fail closed with 2, got %d", code)
	}
}

func TestLiveSkillsChangeOnlyInWorktrees(t *testing.T) {
	h := t.TempDir()
	h, _ = filepath.EvalSymlinks(h)
	t.Setenv("HOME", h)
	t.Setenv("JARVIS_HOME", filepath.Join(h, "jarvis"))
	// A skills checkout configured as a live root, besides the defaults.
	if err := os.MkdirAll(filepath.Join(h, "jarvis"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, "jarvis", "jarvis.json"), []byte(`{"gate":{"skill_roots":["~/.claude/skills","~/src/skills"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(h, "src", "skills", "repo", "skills", "x")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h, ".claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A skill living elsewhere, reached only through the symlink.
	other := filepath.Join(h, "src", "y")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(h, ".claude", "skills", "y")); err != nil {
		t.Fatal(err)
	}
	// An active task worktree beside the live repo, as `jarvis task worktree` makes it.
	wt := filepath.Join(h, "src", "skills", ".jarvis-worktrees", "t2")
	tk, err := task.New(task.NewOpts{Title: "skill", Goal: "g", Kind: "skill"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Update(tk.ID, func(t *task.Task) error {
		t.Status.Worktree = &task.Worktree{Path: wt, Repo: filepath.Join(h, "src", "skills", "repo"), Base: "main", Branch: "jarvis/t2"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	edit := func(p string) Input {
		return Input{ToolName: "Edit", ToolInput: map[string]any{"file_path": p}}
	}
	bash := func(cwd, cmd string) Input {
		return Input{ToolName: "Bash", Cwd: cwd, ToolInput: map[string]any{"command": cmd}}
	}
	for name, c := range map[string]struct {
		in   Input
		deny bool
	}{
		"edit in checkout":           {edit(filepath.Join(skill, "SKILL.md")), true},
		"new file via symlink":       {edit(filepath.Join(h, ".claude", "skills", "y", "new.md")), true},
		"edit in worktree":           {edit(filepath.Join(h, "jarvis", "state", "worktrees", "t1", "skills", "x", "SKILL.md")), false},
		"sed -i on skill":            {bash(h, "sed -i '' 's/a/b/' ~/.claude/skills/x/SKILL.md"), true},
		"git -C commit":              {bash(h, "git -C ~/src/skills/repo commit -am wip"), true},
		"git commit from cwd":        {bash(skill, "git add -A && git commit -m wip"), true},
		"read skill":                 {bash(h, "cat ~/.claude/skills/x/SKILL.md"), false},
		"git log in checkout":        {bash(skill, "git log --oneline -3"), false},
		"commit in worktree":         {bash(filepath.Join(h, "jarvis", "state", "worktrees", "t1"), "git commit -am wip"), false},
		"agent lands a worktree":     {bash(h, "jarvis task land t1"), true},
		"agent creates worktree":     {bash(h, "jarvis task worktree t1 --repo ~/src/skills/repo"), false},
		"edit in sibling worktree":   {edit(filepath.Join(wt, "skills", "x", "SKILL.md")), false},
		"sed in sibling worktree":    {bash(h, "sed -i '' 's/a/b/' ~/src/skills/.jarvis-worktrees/t2/skills/x/SKILL.md"), false},
		"commit in sibling worktree": {bash(wt, "git commit -am wip"), false},
		"copy from worktree to live": {bash(h, "cp ~/src/skills/.jarvis-worktrees/t2/a ~/src/skills/repo/a"), true},
	} {
		d, err := Evaluate(c.in, nil)
		if err != nil || d.Deny != c.deny {
			t.Errorf("%s: deny=%v want %v (%s) %v", name, d.Deny, c.deny, d.Reason, err)
		}
	}
}
