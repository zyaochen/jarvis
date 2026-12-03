package playbook

import (
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/task"
)

func TestSaveUpdateAndScore(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	d := Draft{Op: "new", Name: "csv-summary", Title: "CSV 汇总", When: "把 CSV 按某列汇总成 JSON", Kind: "code",
		Steps: []string{"builder · ccl/medium: write agg.sh", "verify"}, Acceptance: []string{"jq -e .total summary.json"}, TaskIDs: []string{"t1"}}
	if _, err := Save(d, "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(d, "2026-12-01"); err == nil {
		t.Fatal("new over an existing playbook must fail")
	}
	d.Op, d.TaskIDs, d.Pitfalls = "update", []string{"t2"}, []string{"jq missing on CI"}
	if _, err := Save(d, "2026-12-02"); err != nil {
		t.Fatal(err)
	}
	p, err := Get("csv-summary")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Sources, ",") != "t1,t2" || !strings.Contains(p.Body, "jq missing on CI") {
		t.Fatalf("update keeps sources and replaces the body: %+v", p)
	}
	if _, err := Save(Draft{Op: "update", Name: "nope", When: "x", Steps: []string{"s"}}, "d"); err == nil {
		t.Fatal("update of a missing playbook must fail")
	}

	var tasks []*task.Task
	for i, state := range []string{task.Done, task.Done, task.Failed, task.Open} {
		tk, err := task.New(task.NewOpts{Title: "x", Goal: "g", Playbook: "csv-summary", ID: "t" + string(rune('a'+i))})
		if err != nil {
			t.Fatal(err)
		}
		tk.Status.State = state
		tasks = append(tasks, tk)
	}
	s := Score(tasks)["csv-summary"]
	if s.Uses != 4 || s.Wins != 2 || s.Fails != 1 || s.Open != 1 {
		t.Fatalf("score: %+v", s)
	}
}
