package sleep

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/task"
)

const transcript = `{"type":"user","cwd":"/Users/x/docs","message":{"role":"user","content":"改一下分享稿，结论先行"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"我用 overwrite 重写了全文。"}]}}
{"type":"user","message":{"role":"user","content":"不要 overwrite，只做 block 级编辑，密码是 password=hunter2secret"}}
`

const episodeJSON = `{"title":"分享稿改写","goal":"结论先行","outcome":"partial","summary":"重写被纠正","user_corrections":["不要 overwrite，只做 block 级编辑"],"preferences":[],"pitfalls":[],"open_items":["按 block 重做"],"artifacts":[],"reusable_workflow":""}`

func consolidateJSON(taskID string) string {
	return `{"fact_ops":[{"op":"add","name":"feishu-block-edits","file":"","type":"feedback","title":"Feishu block edits","description":"edit Feishu docs block by block, never overwrite","body":"Only block-level edits.\n**Why:** user corrected an overwrite.\n**How to apply:** use block ops.","reason":"explicit correction","evidence":["ep"]},{"op":"update","name":"","file":"../../escape.md","type":"feedback","title":"","description":"","body":"x","reason":"bad","evidence":[]},{"op":"update","name":"","file":"feedback_old.md","type":"feedback","title":"","description":"","body":"also: no overwrite","reason":"seen twice","evidence":["ep"]},{"op":"retire","name":"","file":"feedback_old.md","type":"feedback","title":"","description":"","body":"","reason":"superseded","evidence":["ep"]}],
"profile_proposals":[{"title":"block-level edits","section":"沟通与交付","text":"飞书文档只做 block 级编辑","reason":"corrected","evidence":["ep"]}],
"skill_proposals":[],
"task_updates":[{"task_id":"` + taskID + `","note":"重做中"},{"task_id":"no-such-task","note":"x"}],
"day_summary":"改分享稿，被纠正后按 block 重做。"}`
}

func TestSleepEndToEnd(t *testing.T) {
	userHome := t.TempDir()
	jhome := filepath.Join(userHome, "jarvis")
	t.Setenv("HOME", userHome)
	t.Setenv("JARVIS_HOME", jhome)
	for _, args := range [][]string{{"init", "-q", jhome}, {"-C", jhome, "config", "user.email", "t@example.com"}, {"-C", jhome, "config", "user.name", "t"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	mem := filepath.Join(userHome, "memory")
	if err := os.MkdirAll(mem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mem, "MEMORY.md"), []byte("- [Old](feedback_old.md) — old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mem, "feedback_old.md"), []byte("---\nname: old\n---\nold body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 25, 10, 0, 0, 0, time.Local)
	tp := filepath.Join(userHome, ".claude", "projects", "-Users-x-docs", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(tp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp, []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tp, day, day); err != nil {
		t.Fatal(err)
	}
	tk, err := task.New(task.NewOpts{Title: "分享稿", Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(userHome, "calls.log")
	fakebin.Install(t, "llm-relay", `in=$(cat); echo "$in" >> '`+log+`'
case "$in" in
  *"你是 Jarvis 的「睡眠整理」"*) so='`+strings.ReplaceAll(consolidateJSON(tk.ID), "\n", "")+`' ;;
  *) so='`+episodeJSON+`' ;;
esac
printf '{"type":"result","subtype":"success","is_error":false,"result":"","session_id":"s","total_cost_usd":0.01,"usage":{"input_tokens":1000,"output_tokens":100},"structured_output":%s}\n' "$so"
`)
	cfg := home.Default()
	cfg.MemoryDir = mem
	cfg.Sleep.MinBytes = 10

	plan, err := Run(context.Background(), cfg, Opts{Day: day, DryRun: true})
	if err != nil || plan.Selected != 1 || plan.EstTokens == 0 {
		t.Fatalf("dry run: %+v %v", plan, err)
	}
	rep, err := Run(context.Background(), cfg, Opts{Day: day})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Episodes) != 1 || len(rep.Facts) != 2 || len(rep.FactErrors) != 1 || len(rep.Proposals) != 2 || rep.TaskNotes != 1 || rep.Tokens != 2200 {
		t.Fatalf("report: %+v", rep)
	}
	calls, _ := os.ReadFile(log)
	if strings.Contains(string(calls), "hunter2secret") {
		t.Fatal("secret reached the model")
	}
	fact, err := os.ReadFile(filepath.Join(mem, "feedback_feishu_block_edits.md"))
	if err != nil || !strings.Contains(string(fact), "Only block-level edits.") {
		t.Fatalf("fact not written: %v", err)
	}
	gitlog, _ := exec.Command("git", "-C", jhome, "log", "--format=%s").CombinedOutput()
	if !strings.Contains(string(gitlog), "chore(memory): add feedback_feishu_block_edits.md") || !strings.Contains(string(gitlog), "chore(sleep): digest 2026-11-25") || strings.Count(string(gitlog), "chore(memory)") != 2 {
		t.Fatalf("commits:\n%s", gitlog)
	}
	if old, _ := os.ReadFile(filepath.Join(mem, "feedback_old.md")); !strings.HasPrefix(string(old), "---\nname: old\n---\nold body\n") {
		t.Fatalf("update must keep the old text:\n%s", old)
	}
	if ps, _ := proposal.List("pending"); len(ps) != 2 {
		t.Fatalf("proposals: %d", len(ps))
	}
	if got, _ := task.Load(tk.ID); len(got.Status.Notes) != 1 || got.Status.Notes[0].By != "sleep" {
		t.Fatalf("task note: %+v", got.Status.Notes)
	}
	if _, err := os.Stat(filepath.Join(Dir("2026-11-25"), "SUMMARY.md")); err != nil {
		t.Fatal(err)
	}

	// A second night over the same day finds nothing new.
	again, err := Run(context.Background(), cfg, Opts{Day: day, DryRun: true})
	if err != nil || again.Selected != 0 {
		t.Fatalf("processed session selected again: %+v %v", again, err)
	}
	// The fact change is revertible.
	if err := memory.Revert(mem, rep.Facts[0].ID); err != nil {
		t.Fatal(err)
	}
}
