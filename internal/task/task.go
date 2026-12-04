// Package task is the task ledger: one directory per task holding TASK.md
// (contract), PLAN.md (director's plan), STATUS.json (machine state) and runs/.
package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/variant"
)

// Task states.
const (
	Open          = "open"
	Running       = "running"
	Verified      = "verified"
	AwaitingHuman = "awaiting_human"
	Done          = "done"
	Failed        = "failed"
	Cancelled     = "cancelled"
)

var validStates = map[string]bool{Open: true, Running: true, Verified: true, AwaitingHuman: true, Done: true, Failed: true, Cancelled: true}

// Run is one worker invocation recorded against a task.
type Run struct {
	N      int    `json:"n"`
	At     string `json:"at"`
	Role   string `json:"role"`
	Preset string `json:"preset"`
	Client string `json:"client"`
	Family string `json:"family"`
	Effort string `json:"effort,omitempty"`
	Model  string `json:"model,omitempty"`
	Host   string `json:"host,omitempty"` // ssh destination when the worker ran remotely
	// Variant is what shaped the run (jarvis build, director, profile,
	// playbook); see package variant.
	Variant   map[string]string `json:"variant,omitempty"`
	OK        bool              `json:"ok"`
	Error     string            `json:"error,omitempty"`
	TokensIn  int               `json:"tokens_in"`
	TokensOut int               `json:"tokens_out"`
	CostUSD   float64           `json:"cost_usd"`
	Ms        int64             `json:"ms"`
	Session   string            `json:"session,omitempty"`
}

// CmdResult is one acceptance command outcome.
type CmdResult struct {
	Cmd  string `json:"cmd"`
	Exit int    `json:"exit"`
	Ms   int64  `json:"ms"`
	Tail string `json:"tail,omitempty"`
}

// LLMVerdict is an independent verifier's judgement.
type LLMVerdict struct {
	Preset   string   `json:"preset"`
	Family   string   `json:"family"`
	Verdict  string   `json:"verdict"`
	Findings []string `json:"findings,omitempty"`
	RunN     int      `json:"run_n"`
}

// Verify is one `jarvis verify` result.
type Verify struct {
	At       string      `json:"at"`
	Green    bool        `json:"green"`
	Commands []CmdResult `json:"commands"`
	LLM      *LLMVerdict `json:"llm,omitempty"`
	Head     string      `json:"head,omitempty"` // worktree commit that was verified
}

// Critique is one cheap pre-check by `jarvis critic`.
type Critique struct {
	At       string   `json:"at"`
	Preset   string   `json:"preset"`
	Family   string   `json:"family"`
	Score    int      `json:"score"`
	Verdict  string   `json:"verdict"` // pass | rework
	Findings []string `json:"findings,omitempty"`
	RunN     int      `json:"run_n"`
	Head     string   `json:"head,omitempty"`
}

// Candidate is one attempt of a best-of-N builder round.
type Candidate struct {
	RunN    int     `json:"run_n"`
	Preset  string  `json:"preset"`
	Green   bool    `json:"green"`
	Tokens  int     `json:"tokens"`
	CostUSD float64 `json:"cost_usd"`
	Error   string  `json:"error,omitempty"`
}

// BestOf is one `jarvis run --best-of N` round; Winner indexes Candidates
// (-1 when none went green and nothing was applied).
type BestOf struct {
	At         string      `json:"at"`
	Candidates []Candidate `json:"candidates"`
	Winner     int         `json:"winner"`
}

// Note is a free-form ledger entry.
type Note struct {
	At   string `json:"at"`
	By   string `json:"by"`
	Text string `json:"text"`
}

// Status is STATUS.json.
type Status struct {
	ID                 string     `json:"id"`
	State              string     `json:"state"`
	Created            string     `json:"created"`
	Updated            string     `json:"updated"`
	Summary            string     `json:"summary,omitempty"`
	HumanInterventions int        `json:"human_interventions"`
	RunSeq             int        `json:"run_seq"`
	Runs               []Run      `json:"runs"`
	Verifies           []Verify   `json:"verifies"`
	Notes              []Note     `json:"notes"`
	Worktree           *Worktree  `json:"worktree,omitempty"`
	Critiques          []Critique `json:"critiques,omitempty"`
	BestOf             []BestOf   `json:"best_of,omitempty"`
	Start              *Start     `json:"start,omitempty"`
}

// Task is a loaded task directory.
type Task struct {
	ID     string
	Dir    string
	Doc    *fm.Doc
	Status Status
}

// Title, Kind, Gate, Workdir and Accept read the TASK.md contract.
func (t *Task) Title() string    { return t.Doc.Get("title") }
func (t *Task) Kind() string     { return t.Doc.Get("kind") }
func (t *Task) Gate() string     { return t.Doc.Get("gate") }
func (t *Task) Accept() []string { return t.Doc.List("accept") }

// Playbook is the playbook the task declared it follows ("" if none).
func (t *Task) Playbook() string { return t.Doc.Get("playbook") }

// Source is who opened the task when it was not the director ("" otherwise).
func (t *Task) Source() string { return t.Doc.Get("source") }

// Workdir is where workers and acceptance commands run.
func (t *Task) Workdir() string {
	if w := t.Status.Worktree; w != nil {
		if w.Landed != "" {
			return filepath.Join(w.Repo, w.Sub)
		}
		return filepath.Join(w.Dir(t.ID), w.Sub)
	}
	if w := t.Doc.Get("workdir"); w != "" {
		return home.Expand(w)
	}
	return filepath.Join(t.Dir, "work")
}

// Root is the tasks directory.
func Root() string { return home.Path("tasks") }

// EvalPrefix starts the id of every eval task, and EvalMarker the director
// prompt of every eval run. Recall and the nightly digest skip both, so a
// held-out case never learns from an earlier replay of itself.
const (
	EvalPrefix = "eval-"
	EvalMarker = "这是一次离线评测"
	// HeldOutEnv is set for eval directors and everything they start;
	// recall then hides the tasks that eval cases were captured from.
	HeldOutEnv = "JARVIS_EVAL"
)

// IsEval reports whether id names an eval task.
func IsEval(id string) bool { return strings.HasPrefix(id, EvalPrefix) }

// InEvalWorkdir reports whether dir is inside an eval task's directory.
func InEvalWorkdir(dir string) bool {
	rel, err := filepath.Rel(Root(), filepath.Clean(dir))
	return err == nil && !strings.HasPrefix(rel, "..") && IsEval(rel)
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify keeps lowercase ASCII words joined by dashes.
func Slugify(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		s = "task"
	}
	return s
}

// NewOpts are the inputs of `jarvis task new`.
type NewOpts struct {
	ID         string // optional explicit id (evals)
	Slug       string
	Title      string
	Goal       string
	Boundaries string
	Kind       string
	Gate       string
	Workdir    string
	Accept     []string
	Source     string // who opened it when not the director, e.g. "schedule/weekly-report"
	Playbook   string // playbook the plan follows; its score comes from how this task ends
}

// New creates the task directory, contract, plan stub and status.
func New(o NewOpts) (*Task, error) {
	if err := validateNew(&o); err != nil {
		return nil, err
	}
	id := o.ID
	if id == "" {
		id = uniqueID(home.Now().Format("20060102") + "-" + Slugify(o.Slug))
	}
	dir := filepath.Join(Root(), id)
	if err := os.MkdirAll(filepath.Join(dir, "runs"), 0o755); err != nil {
		return nil, err
	}
	d := fm.New()
	d.Set("id", id)
	d.Set("title", o.Title)
	d.Set("kind", o.Kind)
	d.Set("gate", o.Gate)
	d.Set("workdir", o.Workdir)
	if o.Source != "" {
		d.Set("source", o.Source)
	}
	if o.Playbook != "" {
		d.Set("playbook", o.Playbook)
	}
	d.Set("created", home.Stamp())
	d.SetList("accept", o.Accept)
	d.Body = fmt.Sprintf("\n## Goal\n\n%s\n\n## Boundaries\n\n%s\n", o.Goal, orNone(o.Boundaries))
	t := &Task{ID: id, Dir: dir, Doc: d, Status: Status{ID: id, State: Open, Created: home.Stamp(), Updated: home.Stamp()}}
	if err := home.WriteFile(filepath.Join(dir, "TASK.md"), []byte(d.String())); err != nil {
		return nil, err
	}
	if err := home.WriteFile(filepath.Join(dir, "PLAN.md"), []byte(planStub(id))); err != nil {
		return nil, err
	}
	start := snapshot(dir, t.Workdir())
	t.Status.Start = &start
	if t.Doc.Get("workdir") == "" {
		if err := os.MkdirAll(t.Workdir(), 0o755); err != nil {
			return nil, err
		}
	}
	return t, home.WriteJSON(filepath.Join(dir, "STATUS.json"), t.Status)
}

func validateNew(o *NewOpts) error {
	if o.Title == "" || o.Goal == "" {
		return errors.New("--title and --goal are required")
	}
	if o.Slug == "" {
		o.Slug = o.Title
	}
	if o.Kind == "" {
		o.Kind = "other"
	}
	if o.Gate == "" {
		o.Gate = "G1"
	}
	if !regexp.MustCompile(`^G[0-3]$`).MatchString(o.Gate) {
		return fmt.Errorf("gate must be G0..G3, got %q", o.Gate)
	}
	return nil
}

// NoneStated stands in for an empty contract section.
const NoneStated = "(none stated)"

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return NoneStated
	}
	return s
}

func uniqueID(base string) string {
	id := base
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(Root(), id)); errors.Is(err, os.ErrNotExist) {
			return id
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
}

func planStub(id string) string {
	return "# PLAN — " + id + `

<!-- Director fills this before dispatching. One line per step:
S1 [role=builder preset=cta effort=high deps=-] what / input / output contract
S2 [role=reviewer preset=cxr effort=medium deps=S1] ...
-->
`
}

// Resolve accepts a full id or a unique prefix.
func Resolve(ref string) (string, error) {
	entries, err := os.ReadDir(Root())
	if err != nil {
		return "", err
	}
	var hits []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if e.Name() == ref {
			return ref, nil
		}
		if strings.HasPrefix(e.Name(), ref) || strings.HasSuffix(e.Name(), "-"+ref) {
			hits = append(hits, e.Name())
		}
	}
	switch len(hits) {
	case 0:
		return "", fmt.Errorf("no task %q", ref)
	case 1:
		return hits[0], nil
	}
	return "", fmt.Errorf("task %q is ambiguous: %s", ref, strings.Join(hits, ", "))
}

// Load reads a task by id or unique prefix.
func Load(ref string) (*Task, error) {
	id, err := Resolve(ref)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(Root(), id)
	raw, err := os.ReadFile(filepath.Join(dir, "TASK.md"))
	if err != nil {
		return nil, err
	}
	doc, err := fm.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s/TASK.md: %w", id, err)
	}
	t := &Task{ID: id, Dir: dir, Doc: doc}
	sraw, err := os.ReadFile(filepath.Join(dir, "STATUS.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(sraw, &t.Status); err != nil {
		return nil, fmt.Errorf("%s/STATUS.json: %w", id, err)
	}
	return t, nil
}

// Update applies fn to STATUS.json under an exclusive lock, so parallel
// `jarvis run` calls on one task do not lose each other's records.
func Update(ref string, fn func(t *Task) error) (*Task, error) {
	id, err := Resolve(ref)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(Root(), id, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck // unlock on close anyway
	t, err := Load(id)
	if err != nil {
		return nil, err
	}
	if err := fn(t); err != nil {
		return nil, err
	}
	t.Status.Updated = home.Stamp()
	return t, home.WriteJSON(filepath.Join(t.Dir, "STATUS.json"), t.Status)
}

// SetState changes state with an optional note.
func SetState(ref, state, by, note string) (*Task, error) {
	if !validStates[state] {
		return nil, fmt.Errorf("unknown state %q", state)
	}
	return Update(ref, func(t *Task) error {
		if state == AwaitingHuman && t.Status.State != AwaitingHuman {
			t.Status.HumanInterventions++
		}
		t.Status.State = state
		if note != "" {
			t.Status.Notes = append(t.Status.Notes, Note{At: home.Stamp(), By: by, Text: note})
		}
		return nil
	})
}

// Close finalizes a task. done requires the latest verify to be green.
func Close(ref, state, summary string) (*Task, error) {
	if state != Done && state != Failed && state != Cancelled {
		return nil, fmt.Errorf("close state must be done, failed or cancelled")
	}
	return Update(ref, func(t *Task) error {
		if state == Done {
			v := t.LastVerify()
			if v == nil || !v.Green {
				return fmt.Errorf("task %s has no green verify; run `jarvis verify %s` or close as failed", t.ID, t.ID)
			}
			if w := t.Status.Worktree; w != nil && w.Landed == "" {
				return errUnlanded
			}
		}
		if strings.TrimSpace(summary) == "" {
			return errors.New("--summary is required")
		}
		t.Status.State = state
		t.Status.Summary = summary
		return nil
	})
}

// ReserveRun allocates the next run number (safe under parallel runs).
func ReserveRun(ref string) (*Task, int, error) {
	n := 0
	t, err := Update(ref, func(t *Task) error {
		t.Status.RunSeq++
		n = t.Status.RunSeq
		if t.Status.State == Open {
			t.Status.State = Running
		}
		return nil
	})
	return t, n, err
}

// AddRun appends a finished run.
func AddRun(ref string, r Run) error {
	_, err := Update(ref, func(t *Task) error {
		if r.Variant == nil {
			r.Variant = variant.Current(t.Playbook())
		}
		t.Status.Runs = append(t.Status.Runs, r)
		return nil
	})
	return err
}

// LastVerify returns the newest verify result or nil.
func (t *Task) LastVerify() *Verify {
	if n := len(t.Status.Verifies); n > 0 {
		return &t.Status.Verifies[n-1]
	}
	return nil
}

// List loads every task, oldest first. Broken directories are reported, not hidden.
func List() ([]*Task, error) {
	entries, err := os.ReadDir(Root())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Task
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		t, err := Load(e.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, errors.Join(errs...)
}

// IsOpen reports whether the task still needs work or a decision.
func (t *Task) IsOpen() bool {
	switch t.Status.State {
	case Done, Failed, Cancelled:
		return false
	}
	return true
}

// Pending reports whether the task belongs on the user's to-do views
// (session context, brief, /status, nightly digest): open and not an eval.
func (t *Task) Pending() bool { return t.IsOpen() && !IsEval(t.ID) }

// WriteIndex regenerates tasks/INDEX.md from the task directories.
func WriteIndex() error {
	tasks, err := List()
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Tasks\n\n<!-- generated by `jarvis task index`; do not edit -->\n\n| id | state | kind | gate | title |\n|---|---|---|---|---|\n")
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", t.ID, t.Status.State, t.Kind(), t.Gate(), strings.ReplaceAll(t.Title(), "|", "/"))
	}
	return home.WriteFile(filepath.Join(Root(), "INDEX.md"), []byte(b.String()))
}
