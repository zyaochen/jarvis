package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/variant"
	"github.com/zyaochen/jarvis/internal/verify"
)

// CaptureOpts tune `jarvis eval capture`.
type CaptureOpts struct {
	ID        string   // case id (default: the task slug)
	Setup     []string // replaces the recorded start state
	FromEmpty bool     // the task started from an empty workdir
	Force     bool     // keep acceptance that already passes on the start state
}

// Captured is a new draft case and what the human should look at.
type Captured struct {
	Case     Case
	Path     string
	Warnings []string
}

var datePrefix = regexp.MustCompile(`^\d{8}-`)

// outsidePath spots home-directory paths that a replay will not have.
var outsidePath = regexp.MustCompile(`~/|\$HOME|(^|[\s'"=:])/(Users|home)/`)

// Capture turns a done, green task into a draft eval case: the contract's
// goal becomes the prompt, its acceptance commands the judge, and the start
// state recorded at task creation the setup. The acceptance is run on that
// start state first and must not already pass there.
func Capture(ctx context.Context, cfg home.Config, ref string, o CaptureOpts) (Captured, error) {
	t, err := task.Load(ref)
	if err != nil {
		return Captured{}, err
	}
	switch v := t.LastVerify(); {
	case task.IsEval(t.ID):
		return Captured{}, errors.New("eval tasks cannot be captured")
	case t.Status.State != task.Done || v == nil || !v.Green:
		return Captured{}, fmt.Errorf("task %s is %s; only done tasks whose last verify is green become cases", t.ID, t.Status.State)
	}
	id := o.ID
	if id == "" {
		id = datePrefix.ReplaceAllString(t.ID, "")
	}
	id = task.Slugify(id)
	all, err := AllCases()
	if err != nil {
		return Captured{}, err
	}
	for _, c := range all {
		if c.ID == id {
			return Captured{}, fmt.Errorf("case %s exists; pick another --id", id)
		}
		if c.FromTask == t.ID {
			return Captured{}, fmt.Errorf("task %s is already case %s", t.ID, c.ID)
		}
	}
	out := Captured{Case: Case{ID: id, Title: t.Title(), Kind: t.Kind(), Prompt: promptOf(t), TimeoutMin: 30, FromTask: t.ID, Draft: true}}
	out.Case.Accept, out.Warnings = portableAccept(t)
	setup, warn, err := setupOf(t, id, o)
	if err != nil {
		return Captured{}, err
	}
	out.Case.Setup = setup
	out.Warnings = append(out.Warnings, warn...)
	warn, err = checkStrength(ctx, cfg, out.Case, o.Force)
	if err != nil {
		removeFixture(id)
		return Captured{}, err
	}
	out.Warnings = append(out.Warnings, warn...)
	out.Path = filepath.Join(CapturedDir(), id+".json")
	return out, writeCase(out.Path, out.Case)
}

// promptOf is the contract's goal and boundaries. The user's own words are
// not stored; the human should edit the draft toward them before approving.
func promptOf(t *task.Task) string {
	body := t.Doc.Body
	goal, bounds := body, ""
	if i := strings.Index(body, "## Boundaries"); i >= 0 {
		goal, bounds = body[:i], strings.TrimSpace(body[i+len("## Boundaries"):])
	}
	goal = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(goal), "## Goal"))
	if bounds != "" && bounds != task.NoneStated {
		return goal + "\n\n边界：" + bounds
	}
	return goal
}

// portableAccept rewrites the task's own workdir out of the commands and
// flags paths that will not exist in a replay.
func portableAccept(t *task.Task) ([]string, []string) {
	wd := t.Workdir()
	var cmds, warns []string
	for _, a := range t.Accept() {
		a = strings.ReplaceAll(a, wd+"/", "")
		a = strings.ReplaceAll(a, wd, ".")
		if strings.Contains(a, t.Dir) || strings.Contains(a, home.Dir()) || outsidePath.MatchString(a) {
			warns = append(warns, "acceptance uses a path outside the workdir: "+a)
		}
		cmds = append(cmds, a)
	}
	return cmds, warns
}

func setupOf(t *task.Task, id string, o CaptureOpts) ([]string, []string, error) {
	st := t.Status.Start
	switch {
	case o.Setup != nil:
		return o.Setup, nil, nil
	case o.FromEmpty:
		return nil, nil, nil
	case st == nil:
		return nil, nil, fmt.Errorf("task %s has no recorded start state (it predates snapshots); pass --setup '<command>' (repeatable) or --from-empty", t.ID)
	case st.Empty:
		return nil, nil, nil
	case st.Repo != "":
		tree := st.Commit
		if st.Sub != "" {
			tree += ":" + st.Sub
		}
		warns := []string{"setup reads " + st.Repo + " at " + st.Commit[:min(7, len(st.Commit))] + "; the case breaks if that repo moves or loses the commit"}
		if st.Dirty {
			warns = append(warns, "the workdir had uncommitted changes when the task started; they are not in the setup")
		}
		return []string{fmt.Sprintf("git -C %s archive --format=tar %s | tar -xf -", shellQuote(st.Repo), shellQuote(tree))}, warns, nil
	case st.Archive != "":
		dst := filepath.Join(CapturedDir(), id, task.StartArchive)
		if err := copyFile(filepath.Join(t.Dir, st.Archive), dst); err != nil {
			return nil, nil, err
		}
		return []string{`tar -xzf "${JARVIS_HOME:-$HOME/jarvis}/evals/captured/` + id + `/` + task.StartArchive + `"`}, nil, nil
	}
	return nil, nil, fmt.Errorf("task %s has no start snapshot (%s); pass --setup '<command>' or --from-empty", t.ID, st.Skipped)
}

// checkStrength runs the setup in a scratch dir and the acceptance on what
// it produced. Acceptance that passes before any work is done does not test
// the task.
func checkStrength(ctx context.Context, cfg home.Config, c Case, force bool) ([]string, error) {
	dir, err := os.MkdirTemp("", "jarvis-capture-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // scratch
	timeout := time.Duration(cfg.VerifyTimeoutSec) * time.Second
	for _, r := range verify.Commands(ctx, dir, c.Setup, timeout) {
		if r.Exit != 0 {
			return nil, fmt.Errorf("setup failed (exit %d): %s\n%s", r.Exit, r.Cmd, r.Tail)
		}
	}
	var warns []string
	passing := 0
	for _, r := range verify.Commands(ctx, dir, c.Accept, timeout) {
		if r.Exit == 0 {
			passing++
			warns = append(warns, "passes before any work is done: "+r.Cmd)
		}
	}
	if passing == len(c.Accept) && !force {
		return nil, errors.New("every acceptance command already passes on the start state, so the case cannot tell a good result from no work; tighten the task's acceptance or pass --force")
	}
	return warns, nil
}

// Approve freezes a draft: it becomes runnable and its digest is recorded,
// so later edits stop it from running until approved again. Human only.
func Approve(id string) (Case, error) {
	path := filepath.Join(CapturedDir(), id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Case{}, fmt.Errorf("no captured case %s: %w", id, err)
	}
	var c Case
	if err := json.Unmarshal(raw, &c); err != nil {
		return Case{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(c.Accept) == 0 {
		return Case{}, fmt.Errorf("case %s has no acceptance commands", id)
	}
	c.Draft, c.Approved, c.Digest = false, home.Stamp(), Digest(c)
	if err := writeCase(path, c); err != nil {
		return Case{}, err
	}
	_, err = gitx.Commit(home.Dir(), []string{filepath.Join("evals", "captured", id+".json"), filepath.Join("evals", "captured", id)}, "feat(eval): approve case "+id)
	return c, err
}

// Digest covers everything that decides a case's outcome: prompt, setup
// (and its fixture), acceptance, kind and timeout.
func Digest(c Case) string {
	raw, _ := json.Marshal([]any{c.Kind, c.Prompt, c.Setup, c.Accept, c.TimeoutMin, //nolint:errcheck // plain values always marshal
		variant.FileHash(filepath.Join(CapturedDir(), c.ID, task.StartArchive))})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// Describe renders a variant on one line, keys sorted.
func Describe(v map[string]string) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + v[k]
	}
	return strings.Join(parts, " ")
}

func writeCase(path string, c Case) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return home.WriteFile(path, append(raw, '\n'))
}

func removeFixture(id string) {
	os.RemoveAll(filepath.Join(CapturedDir(), id)) //nolint:errcheck // only a capture's own fixture
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
