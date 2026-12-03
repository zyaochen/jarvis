package task

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// liveRepo is a skills checkout on main with one skill.
func liveRepo(t *testing.T) string {
	t.Helper()
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitT(t, repo, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(repo, "skills", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "skills", "x", "SKILL.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", "-A")
	gitT(t, repo, "commit", "-qm", "v1")
	return repo
}

func greenAt(t *testing.T, id, head string) {
	t.Helper()
	if _, err := Update(id, func(t *Task) error {
		t.Status.Verifies = append(t.Status.Verifies, Verify{Green: true, Head: head})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSkillChangeStaysOutOfTheLiveRepoUntilLanded(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	repo := liveRepo(t)
	tk, err := New(NewOpts{Title: "skill", Goal: "g", Kind: "skill"})
	if err != nil {
		t.Fatal(err)
	}
	if tk, err = AddWorktree(tk.ID, filepath.Join(repo, "skills", "x"), ""); err != nil {
		t.Fatal(err)
	}
	wd := tk.Workdir()
	if wd != filepath.Join(filepath.Dir(repo), WorktreeParent, tk.ID, "skills", "x") {
		t.Fatalf("workdir %s", wd)
	}
	if err := os.WriteFile(filepath.Join(wd, "SKILL.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, wd, "commit", "-qam", "v2")
	if live, _ := os.ReadFile(filepath.Join(repo, "skills", "x", "SKILL.md")); string(live) != "v1\n" {
		t.Fatalf("live skill changed before landing: %q", live)
	}
	head := gitT(t, wd, "rev-parse", "HEAD")

	greenAt(t, tk.ID, "stale")
	if _, err := Close(tk.ID, Done, "s"); !errors.Is(err, errUnlanded) {
		t.Fatalf("close done must wait for land, got %v", err)
	}
	if _, err := Land(tk.ID); err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("land must refuse a commit that was not the one verified: %v", err)
	}
	greenAt(t, tk.ID, head)
	got, err := Land(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.State != Done || got.Status.Worktree.Landed != head || gitT(t, repo, "rev-parse", "HEAD") != head {
		t.Fatalf("not landed: %+v", got.Status)
	}
	if _, err := os.Stat(got.Status.Worktree.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree left behind: %v", err)
	}
	if out := gitT(t, repo, "branch", "--list", "jarvis/*"); out != "" {
		t.Fatalf("owned branch left behind: %s", out)
	}
	if got.Workdir() != filepath.Join(repo, "skills", "x") {
		t.Fatalf("landed workdir %s", got.Workdir())
	}
}

func TestWorktreeOnAnExistingBranch(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	repo := liveRepo(t)
	gitT(t, repo, "branch", "feat")
	tk, err := New(NewOpts{Title: "skill", Goal: "g", Kind: "skill"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddWorktree(tk.ID, repo, "main"); err == nil {
		t.Fatal("the live repo's own branch cannot be checked out twice")
	}
	got, err := AddWorktree(tk.ID, repo, "feat")
	if err != nil || got.Status.Worktree.Base != "main" || got.Status.Worktree.Owned {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := AddWorktree(tk.ID, repo, ""); err == nil {
		t.Fatal("a task has at most one worktree")
	}
}
