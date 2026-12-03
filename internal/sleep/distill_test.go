package sleep

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/playbook"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/task"
)

func doneTask(t *testing.T, id, pb string, runs int) {
	t.Helper()
	if _, err := task.New(task.NewOpts{ID: id, Title: "Aggregate " + id, Goal: "g", Accept: []string{"true"}, Playbook: pb}); err != nil {
		t.Fatal(err)
	}
	if _, err := task.Update(id, func(tk *task.Task) error {
		for i := 1; i <= runs; i++ {
			tk.Status.Runs = append(tk.Status.Runs, task.Run{N: i, Role: "builder", Preset: "ccl", OK: true})
		}
		tk.Status.Verifies = append(tk.Status.Verifies, task.Verify{Green: true})
		tk.Status.State, tk.Status.Summary = task.Done, "ok"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlaybooksAreDistilledOnceAndPromotedAfterWins(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	cfg := home.Default()
	ctx := context.Background()
	log := fakebin.ClaudeResult(t, "", `{"drafts":[{"op":"new","name":"csv-summary","title":"CSV 汇总","when":"把 CSV 汇总成 JSON","kind":"code","steps":["builder · ccl/medium: agg.sh","jarvis verify"],"acceptance":["jq -e .total summary.json"],"pitfalls":[],"task_ids":["t-multi"]}]}`)
	doneTask(t, "t-one", "", 1) // one-shot: nothing to learn
	doneTask(t, "t-multi", "", 2)

	rep := &Report{}
	growPlaybooks(ctx, cfg, "2026-12-03", rep)
	if len(rep.Failures) > 0 || strings.Join(rep.Playbooks, ",") != "new csv-summary" {
		t.Fatalf("distill: %+v", rep)
	}
	calls := func() int {
		raw, _ := os.ReadFile(log)
		return strings.Count(string(raw), "ARGS ")
	}
	prompt, _ := os.ReadFile(log)
	if calls() != 1 || strings.Contains(string(prompt), "## 任务 t-one") || !strings.Contains(string(prompt), "## 任务 t-multi") {
		t.Fatalf("only the multi-step task should be read once:\n%s", prompt)
	}
	rep = &Report{}
	growPlaybooks(ctx, cfg, "2026-12-04", rep)
	if calls() != 1 || len(rep.Playbooks) != 0 {
		t.Fatalf("a distilled task is not read again: calls=%d %+v", calls(), rep)
	}

	// Three green tasks that followed the playbook make it a skill proposal, once.
	for _, id := range []string{"u1", "u2", "u3"} {
		doneTask(t, id, "csv-summary", 1)
	}
	growPlaybooks(ctx, cfg, "2026-12-05", rep)
	growPlaybooks(ctx, cfg, "2026-12-06", rep)
	ps, err := proposal.List("pending")
	if err != nil || len(ps) != 1 || ps[0].Kind != proposal.Skill || !strings.Contains(ps[0].Title, "csv-summary") {
		t.Fatalf("want exactly one skill proposal: %+v %v", ps, err)
	}
	if p, _ := playbook.Get("csv-summary"); p.Promoted != ps[0].ID {
		t.Fatalf("playbook should remember its proposal: %+v", p)
	}
}
