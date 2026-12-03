package bestof

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

// fakeBuilders: preset ccm writes a passing out.txt at a higher cost, cta a
// passing one more cheaply, ccl a failing one.
func fakeBuilders(t *testing.T) {
	fakebin.Install(t, "llm-relay", `cat >/dev/null
case "$2" in
ccm) echo good > out.txt; cost=0.05 ;;
cta) echo good > out.txt; echo extra > new.txt; cost=0.01 ;;
*)   echo bad > out.txt; cost=0.001 ;;
esac
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s","total_cost_usd":'$cost',"usage":{"input_tokens":10,"output_tokens":5}}'
`)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBestOfPlainDirKeepsTheGreenCandidate(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	fakeBuilders(t)
	tk, err := task.New(task.NewOpts{Title: "T", Goal: "g", Accept: []string{"grep -q good out.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	round, err := Run(context.Background(), home.Default(), tk.ID, Opts{N: 2, Presets: []string{"ccl", "ccm"}, Spec: runner.Spec{Role: "builder", Prompt: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	if round.Winner != 1 || round.Candidates[0].Green || !round.Candidates[1].Green {
		t.Fatalf("the failing cheap candidate must lose: %+v", round)
	}
	if raw, _ := os.ReadFile(filepath.Join(tk.Workdir(), "out.txt")); strings.TrimSpace(string(raw)) != "good" {
		t.Fatalf("winner not applied: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(tk.Dir, "cand")); !os.IsNotExist(err) {
		t.Fatal("candidate copies should be removed")
	}
	got, _ := task.Load(tk.ID)
	if len(got.Status.Runs) != 2 || len(got.Status.BestOf) != 1 {
		t.Fatalf("ledger: runs=%d bestof=%d", len(got.Status.Runs), len(got.Status.BestOf))
	}
}

func TestBestOfRepoAppliesTheCheapestGreenAsAPatch(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull) // no global hooks or signing in the scratch repo
	fakeBuilders(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "out.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", "init")
	tk, err := task.New(task.NewOpts{Title: "T", Goal: "g", Workdir: repo, Accept: []string{"grep -q good out.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	round, err := Run(context.Background(), home.Default(), tk.ID, Opts{N: 2, Presets: []string{"ccm", "cta"}, Spec: runner.Spec{Role: "builder", Prompt: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	if round.Winner != 1 {
		t.Fatalf("both green: the cheaper (cta) wins: %+v", round)
	}
	if raw, _ := os.ReadFile(filepath.Join(repo, "new.txt")); strings.TrimSpace(string(raw)) != "extra" {
		t.Fatal("the winner's new file should be applied")
	}
	if wts := git(t, repo, "worktree", "list"); strings.Count(wts, "\n") != 0 {
		t.Fatalf("candidate worktrees should be gone:\n%s", wts)
	}
	// A dirty repo is refused: candidates would miss the uncommitted work.
	if _, err := Run(context.Background(), home.Default(), tk.ID, Opts{N: 2, Presets: []string{"cta"}, Spec: runner.Spec{Role: "builder", Prompt: "p"}}); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("dirty repo: %v", err)
	}
}
