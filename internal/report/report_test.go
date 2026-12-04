package report

import (
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

func TestComputeByVariant(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	if err := home.WriteFile(home.Path("CLAUDE.md"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	mk := func(green bool) {
		tk, err := task.New(task.NewOpts{Title: "t", Goal: "g"})
		if err != nil {
			t.Fatal(err)
		}
		if err := task.AddRun(tk.ID, task.Run{N: 1, Role: "builder", OK: true, CostUSD: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := task.Update(tk.ID, func(t *task.Task) error {
			t.Status.Verifies = append(t.Status.Verifies, task.Verify{Green: green})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	mk(true)
	mk(false)
	if err := home.WriteFile(home.Path("CLAUDE.md"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	mk(true)
	if _, err := task.New(task.NewOpts{Title: "no runs", Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	groups, err := ComputeBy(7, false, "director")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 || groups["unknown"].Tasks != 1 {
		t.Fatalf("want two director versions and one unknown: %+v", groups)
	}
	var v1 Metrics
	for k, m := range groups {
		if k != "unknown" && m.Tasks == 2 {
			v1 = m
		}
	}
	if v1.FirstPassGreen != 1 || v1.Verified != 2 || v1.CostUSD != 2 {
		t.Fatalf("v1 metrics: %+v", v1)
	}
	if md := MarkdownBy(groups, "director", 7); !strings.Contains(md, "50%（1/2）") {
		t.Fatalf("table:\n%s", md)
	}
	if _, err := ComputeBy(7, false, "nope"); err == nil {
		t.Fatal("unknown key must fail")
	}
}
