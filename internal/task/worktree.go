package task

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
)

// Worktree is the git worktree a task's workers edit instead of the live
// checkout. Skill repos are symlinked into ~/.claude/skills, so a change saved
// in the checkout is live for every session at once; in a worktree it stays
// out until the human lands it with `jarvis task land`.
type Worktree struct {
	Path   string `json:"path,omitempty"` // the worktree; "" means the legacy WorktreeDir
	Repo   string `json:"repo"`           // live checkout (toplevel)
	Sub    string `json:"sub,omitempty"`  // workdir inside the repo
	Branch string `json:"branch"`
	Base   string `json:"base"`             // branch the change lands on
	Owned  bool   `json:"owned"`            // branch created by jarvis, deleted after landing
	Landed string `json:"landed,omitempty"` // commit fast-forwarded onto Base
}

// WorktreeDir is where worktrees made before 2026-11-30 live.
func WorktreeDir(id string) string { return home.Path("state", "worktrees", id) }

// WorktreeParent is the directory new worktrees go in: a sibling of the
// repo, so anything a tool looks up above the repo (for skills, the
// umbrella's skills.config.json and skillctl) resolves the same way.
const WorktreeParent = ".jarvis-worktrees"

// Dir is where this worktree is checked out.
func (w *Worktree) Dir(id string) string {
	if w.Path != "" {
		return w.Path
	}
	return WorktreeDir(id)
}

// ActiveWorktrees lists the checked-out, not yet landed task worktrees.
func ActiveWorktrees() []string {
	tasks, _ := List() // best effort: an unreadable task just isn't exempt
	var out []string
	for _, t := range tasks {
		if w := t.Status.Worktree; w != nil && w.Landed == "" {
			out = append(out, w.Dir(t.ID))
		}
	}
	return out
}

// Head is the worktree's current commit ("" when the task has none or it
// has landed).
func (t *Task) Head() (string, error) {
	w := t.Status.Worktree
	if w == nil || w.Landed != "" {
		return "", nil
	}
	return gitx.Run(w.Dir(t.ID), "rev-parse", "HEAD")
}

// AddWorktree checks dir's repo out into a worktree for the task. With
// branch == "" it starts jarvis/<id> from the live HEAD; otherwise it checks
// out an existing branch, which must not be the one the live repo is on.
// The change later lands on the branch the live repo is on now.
func AddWorktree(ref, dir, branch string) (*Task, error) {
	real, err := filepath.EvalSymlinks(home.Expand(dir))
	if err != nil {
		return nil, err
	}
	top, err := gitx.Run(real, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%s is not in a git repo: %s", dir, top)
	}
	sub, err := filepath.Rel(top, real)
	if err != nil {
		return nil, err
	}
	if sub == "." {
		sub = ""
	}
	base, err := gitx.Run(top, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("%s has a detached HEAD; check out the branch the change should land on", top)
	}
	if branch == base {
		return nil, fmt.Errorf("%s is checked out in the live repo; switch the live repo to the landing branch first", branch)
	}
	return Update(ref, func(t *Task) error {
		if t.Status.Worktree != nil {
			return fmt.Errorf("task %s already has a worktree on %s", t.ID, t.Status.Worktree.Branch)
		}
		path := filepath.Join(filepath.Dir(top), WorktreeParent, t.ID)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		w := &Worktree{Path: path, Repo: top, Sub: sub, Base: base, Branch: branch}
		args := []string{"worktree", "add", path, branch}
		if branch == "" {
			w.Branch, w.Owned = "jarvis/"+t.ID, true
			args = []string{"worktree", "add", "-b", w.Branch, path, "HEAD"}
		}
		if out, err := gitx.Run(top, args...); err != nil {
			return fmt.Errorf("git worktree add: %v: %s", err, out)
		}
		t.Status.Worktree = w
		if head, err := gitx.Run(top, "rev-parse", "HEAD"); err == nil {
			t.Status.Start = &Start{Repo: top, Commit: head, Sub: sub}
		}
		t.Status.Notes = append(t.Status.Notes, Note{At: home.Stamp(), By: "director",
			Text: fmt.Sprintf("worktree %s on %s, lands on %s of %s", path, w.Branch, base, top)})
		return nil
	})
}

// Land fast-forwards the live repo onto the worktree commit that last
// verified green, removes the worktree and closes the task as done. Only
// the human runs it (the gate denies it to agents).
func Land(ref string) (*Task, error) {
	return Update(ref, func(t *Task) error {
		w := t.Status.Worktree
		switch {
		case w == nil:
			return fmt.Errorf("task %s has no worktree; nothing to land", t.ID)
		case w.Landed != "":
			return fmt.Errorf("task %s already landed %s", t.ID, w.Landed)
		}
		v := t.LastVerify()
		if v == nil || !v.Green {
			return fmt.Errorf("task %s has no green verify; run `jarvis verify %s` first", t.ID, t.ID)
		}
		path := w.Dir(t.ID)
		head, err := gitx.Run(path, "rev-parse", "HEAD")
		if err != nil {
			return fmt.Errorf("worktree %s: %s", path, head)
		}
		if v.Head != head {
			return fmt.Errorf("the worktree is at %.8s but the last green verify saw %.8s; run `jarvis verify %s` again", head, v.Head, t.ID)
		}
		if out, err := gitx.Run(path, "status", "--porcelain", "--untracked-files=no"); err != nil || out != "" {
			return fmt.Errorf("worktree %s has uncommitted changes:\n%s", path, out)
		}
		if cur, err := gitx.Run(w.Repo, "symbolic-ref", "--short", "HEAD"); err != nil || cur != w.Base {
			return fmt.Errorf("the live repo %s is on %q, not %s; switch it back first", w.Repo, cur, w.Base)
		}
		if out, err := gitx.Run(w.Repo, "merge", "--ff-only", w.Branch); err != nil {
			return fmt.Errorf("cannot fast-forward %s to %s: %s\nrebase the worktree onto %s and verify again", w.Base, w.Branch, out, w.Base)
		}
		w.Landed = head
		// Tracked files are clean (checked above); --force only drops
		// untracked scratch such as __pycache__.
		note := fmt.Sprintf("landed %.8s on %s of %s", head, w.Base, w.Repo)
		if out, err := gitx.Run(w.Repo, "worktree", "remove", "--force", path); err != nil {
			note += "; worktree not removed: " + out
		}
		if w.Owned {
			if out, err := gitx.Run(w.Repo, "branch", "-d", w.Branch); err != nil {
				note += "; branch not deleted: " + out
			}
		}
		t.Status.Notes = append(t.Status.Notes, Note{At: home.Stamp(), By: "human", Text: note})
		t.Status.State = Done
		t.Status.Summary = strings.TrimSpace(note + "\n" + t.Status.Summary)
		return nil
	})
}

var errUnlanded = errors.New("this task's change sits in a worktree; it closes as done only through `jarvis task land` (the human's step)")
