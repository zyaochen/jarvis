package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const claudeTranscript = `{"type":"user","cwd":"/Users/x/repo","message":{"role":"user","content":"把 README 改成使用手册 <system-reminder>noise</system-reminder>"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret thoughts"},{"type":"text","text":"好的，先读一下。"},{"type":"tool_use","name":"Bash","input":{"command":"cat README.md"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"HUGE TOOL OUTPUT"}]}}
{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-stdout>meta</local-command-stdout>"}}
{"type":"user","message":{"role":"user","content":"不对，别用 overwrite，token=sk-ant-api03-AbCdEfGhIjKlMnOpQrStUv"}}
{"type":"ai-title","aiTitle":"README 改写"}
`

const codexTranscript = `{"type":"session_meta","payload":{"cwd":"/Users/x/svc"}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"system stuff"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>env</environment_context>"},{"type":"input_text","text":"修一下 flaky test"}]}}
{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"go\",\"test\"]}"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已修复，原因是时间依赖。"}]}}
`

func TestCollectCondensesAndRedacts(t *testing.T) {
	root := t.TempDir()
	claudeRoot := filepath.Join(root, "projects")
	codexRoot := filepath.Join(root, "codex")
	day := time.Date(2026, 11, 25, 15, 0, 0, 0, time.Local)
	write := func(p, s string, mod time.Time) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(claudeRoot, "-Users-x-repo", "a.jsonl"), claudeTranscript, day)
	write(filepath.Join(claudeRoot, "-private-tmp-eval", "b.jsonl"), claudeTranscript, day)
	write(filepath.Join(claudeRoot, "-Users-x-repo", "old.jsonl"), claudeTranscript, day.AddDate(0, 0, -2))
	write(filepath.Join(codexRoot, "2026", "11", "25", "c.jsonl"), codexTranscript, day)

	got, err := Collect(Filter{Day: day, MinBytes: 10, SkipPrefixes: []string{"-private-tmp"}, Processed: map[string]int64{}, MaxChars: 5000, ClaudeRoot: claudeRoot, CodexRoot: codexRoot})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 sessions (skip tmp + other day), got %d: %+v", len(got), got)
	}
	var claude, codex Session
	for _, s := range got {
		if s.Client == "claude" {
			claude = s
		} else {
			codex = s
		}
	}
	for _, bad := range []string{"noise", "secret thoughts", "HUGE TOOL OUTPUT", "meta", "AbCdEfGhIj"} {
		if strings.Contains(claude.Text, bad) {
			t.Errorf("claude text leaked %q:\n%s", bad, claude.Text)
		}
	}
	for _, good := range []string{"USER: 把 README 改成使用手册", "AGENT: 好的", "[tool Bash] cat README.md", "别用 overwrite"} {
		if !strings.Contains(claude.Text, good) {
			t.Errorf("claude text missing %q:\n%s", good, claude.Text)
		}
	}
	if claude.Title != "README 改写" || claude.Cwd != "/Users/x/repo" {
		t.Errorf("title/cwd: %q %q", claude.Title, claude.Cwd)
	}
	if strings.Contains(codex.Text, "system stuff") || strings.Contains(codex.Text, "env") || !strings.Contains(codex.Text, "修一下 flaky test") || !strings.Contains(codex.Text, "[tool shell]") {
		t.Errorf("codex text:\n%s", codex.Text)
	}

	processed := map[string]int64{got[0].Path: got[0].Size, got[1].Path: got[1].Size}
	again, err := Collect(Filter{Day: day, MinBytes: 10, Processed: processed, MaxChars: 5000, ClaudeRoot: claudeRoot, CodexRoot: codexRoot, SkipPrefixes: []string{"-private-tmp"}})
	if err != nil || len(again) != 0 {
		t.Fatalf("processed sessions must be skipped: %d %v", len(again), err)
	}
}

func TestClipKeepsHeadAndTail(t *testing.T) {
	s := strings.Repeat("a", 50) + strings.Repeat("z", 50)
	c := clip(s, 40)
	if !strings.HasPrefix(c, "aaa") || !strings.HasSuffix(c, "zzz") || len([]rune(c)) > 60 {
		t.Fatalf("clip: %q", c)
	}
}

func TestCollectSkipsEvalReplays(t *testing.T) {
	h := t.TempDir()
	t.Setenv("JARVIS_HOME", h)
	claudeRoot := filepath.Join(t.TempDir(), "projects")
	day := time.Date(2026, 11, 25, 15, 0, 0, 0, time.Local)
	write := func(dir, name, s string) {
		p := filepath.Join(claudeRoot, dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, day, day); err != nil {
			t.Fatal(err)
		}
	}
	worker := strings.Replace(claudeTranscript, "/Users/x/repo", filepath.Join(h, "tasks", "eval-20261125-1000-roman", "work"), 1)
	director := strings.Replace(claudeTranscript, "把 README 改成使用手册", "这是一次离线评测，用户不在线", 1)
	realTask := strings.Replace(claudeTranscript, "/Users/x/repo", filepath.Join(h, "tasks", "20261125-readme", "work"), 1)
	write("-eval-worker", "a.jsonl", worker)
	write("-jarvis", "b.jsonl", director)
	write("-real", "c.jsonl", realTask)

	got, err := Collect(Filter{Day: day, MinBytes: 10, Processed: map[string]int64{}, MaxChars: 5000, ClaudeRoot: claudeRoot, CodexRoot: filepath.Join(t.TempDir(), "none")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Project != "-real" {
		t.Fatalf("only the real task's session should be digested, got %+v", got)
	}
}
