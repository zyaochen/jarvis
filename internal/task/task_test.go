package task

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestNewLoadCloseLifecycle(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	tk, err := New(NewOpts{Title: "Write README", Goal: "a usable manual", Kind: "doc", Accept: []string{"test -s README.md", "grep -q '## 用法' README.md"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(tk.ID, "-write-readme") {
		t.Errorf("id %q", tk.ID)
	}
	if _, err := os.Stat(tk.Workdir()); err != nil {
		t.Errorf("default workdir not created: %v", err)
	}
	got, err := Load(tk.ID[len("20060102-"):]) // suffix lookup
	if err != nil {
		t.Fatal(err)
	}
	if acc := got.Accept(); len(acc) != 2 || acc[1] != "grep -q '## 用法' README.md" {
		t.Fatalf("accept round-trip: %q", acc)
	}
	if _, err := Close(tk.ID, Done, "shipped"); err == nil {
		t.Fatal("done without a green verify must be refused")
	}
	if _, err := Update(tk.ID, func(t *Task) error {
		t.Status.Verifies = append(t.Status.Verifies, Verify{Green: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Close(tk.ID, Done, ""); err == nil {
		t.Fatal("summary is required")
	}
	closed, err := Close(tk.ID, Done, "README.md written; acceptance green")
	if err != nil || closed.Status.State != Done {
		t.Fatalf("close: %v %v", closed, err)
	}
	if err := WriteIndex(); err != nil {
		t.Fatal(err)
	}
	idx, _ := os.ReadFile(filepath.Join(Root(), "INDEX.md"))
	if !strings.Contains(string(idx), tk.ID+" | done | doc") {
		t.Fatalf("index:\n%s", idx)
	}
}

func TestSetStateCountsInterventions(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	tk, err := New(NewOpts{Title: "x", Goal: "y"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{AwaitingHuman, AwaitingHuman, Running, AwaitingHuman} {
		if _, err := SetState(tk.ID, s, "director", "why"); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := Load(tk.ID)
	if got.Status.HumanInterventions != 2 || len(got.Status.Notes) != 4 {
		t.Fatalf("interventions=%d notes=%d", got.Status.HumanInterventions, len(got.Status.Notes))
	}
	if _, err := SetState(tk.ID, "bogus", "", ""); err == nil {
		t.Fatal("unknown state must fail")
	}
}

func TestReserveRunIsUniqueUnderConcurrency(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	tk, err := New(NewOpts{Title: "x", Goal: "y"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[int]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, n, err := ReserveRun(tk.ID)
			if err != nil {
				t.Error(err)
				return
			}
			if err := AddRun(tk.ID, Run{N: n}); err != nil {
				t.Error(err)
			}
			mu.Lock()
			seen[n] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	got, _ := Load(tk.ID)
	if len(seen) != 20 || len(got.Status.Runs) != 20 || got.Status.State != Running {
		t.Fatalf("unique=%d runs=%d state=%s", len(seen), len(got.Status.Runs), got.Status.State)
	}
}

func TestResolveAmbiguity(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	a, _ := New(NewOpts{Slug: "alpha", Title: "a", Goal: "g"})
	if _, err := New(NewOpts{Slug: "alpha", Title: "a", Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	if id, err := Resolve(a.ID); err != nil || id != a.ID {
		t.Fatalf("exact id: %s %v", id, err)
	}
	if id, err := Resolve("alpha"); err != nil || id != a.ID {
		t.Fatalf("slug suffix must resolve to the exact slug, got %s %v", id, err)
	}
	if _, err := Resolve(a.ID[:4]); err == nil {
		t.Fatal("a date prefix shared by two tasks must be ambiguous")
	}
}

func TestEvalTasksAreNeverPending(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	real, err := New(NewOpts{Title: "real", Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := New(NewOpts{ID: EvalPrefix + "20261127-1000-roman", Title: "eval", Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	if !real.Pending() || ev.Pending() || !ev.IsOpen() {
		t.Fatalf("real pending=%v eval pending=%v open=%v", real.Pending(), ev.Pending(), ev.IsOpen())
	}
}
