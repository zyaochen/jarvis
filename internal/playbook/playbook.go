// Package playbook keeps what worked: playbooks/<name>.md distilled at night
// from tasks that went green, recalled by the director before it plans, and
// scored by the tasks that used them. A playbook that keeps winning becomes
// a skill proposal; playbooks themselves live in the Jarvis home, so writing
// one never touches a live skill.
package playbook

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/task"
)

// Playbook is one playbooks/<name>.md.
type Playbook struct {
	Name     string
	Path     string
	Title    string
	When     string // one line: which requests it fits
	Kind     string
	Sources  []string // task ids it was distilled from
	Promoted string   // proposal id once suggested as a skill
	Body     string
}

// Stats is how tasks that declared a playbook ended.
type Stats struct {
	Uses, Wins, Fails, Open int
	Tasks                   []string
}

// Draft is a new or revised playbook from the nightly distill.
type Draft struct {
	Op         string   `json:"op"` // new | update
	Name       string   `json:"name"`
	Title      string   `json:"title"`
	When       string   `json:"when"`
	Kind       string   `json:"kind"`
	Steps      []string `json:"steps"`
	Acceptance []string `json:"acceptance"`
	Pitfalls   []string `json:"pitfalls"`
	TaskIDs    []string `json:"task_ids"`
}

var nameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Dir is where playbooks live.
func Dir() string { return home.Path("playbooks") }

// List loads every playbook, sorted by name.
func List() ([]*Playbook, error) {
	files, err := filepath.Glob(filepath.Join(Dir(), "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Playbook
	var errs []error
	for _, f := range files {
		p, err := load(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, p)
	}
	return out, errors.Join(errs...)
}

// Get loads one playbook.
func Get(name string) (*Playbook, error) {
	p, err := load(filepath.Join(Dir(), name+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no playbook %q (see `jarvis playbook list`)", name)
	}
	return p, err
}

func load(path string) (*Playbook, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d, err := fm.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &Playbook{Name: strings.TrimSuffix(filepath.Base(path), ".md"), Path: path, Title: d.Get("title"),
		When: d.Get("when"), Kind: d.Get("kind"), Sources: d.List("sources"), Promoted: d.Get("promoted"), Body: d.Body}, nil
}

// Save writes a draft: a new file, or a revision of an existing one that
// keeps its sources (git keeps the old text). It returns the file path.
func Save(dr Draft, date string) (string, error) {
	if !nameRe.MatchString(dr.Name) {
		return "", fmt.Errorf("playbook name %q must be kebab-case", dr.Name)
	}
	if len(dr.Steps) == 0 || strings.TrimSpace(dr.When) == "" {
		return "", fmt.Errorf("playbook %s: when and steps are required", dr.Name)
	}
	path := filepath.Join(Dir(), dr.Name+".md")
	sources := dr.TaskIDs
	promoted := ""
	switch old, err := load(path); {
	case err == nil && dr.Op == "new":
		return "", fmt.Errorf("playbook %s exists; use update", dr.Name)
	case err == nil:
		sources = merge(old.Sources, dr.TaskIDs)
		promoted = old.Promoted
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	case dr.Op == "update":
		return "", fmt.Errorf("playbook %s does not exist; use new", dr.Name)
	}
	d := fm.New()
	d.Set("name", dr.Name)
	d.Set("title", redact.String(dr.Title))
	d.Set("when", redact.String(oneLine(dr.When)))
	d.Set("kind", dr.Kind)
	d.SetList("sources", sources)
	d.Set("updated", date)
	d.Set("promoted", promoted)
	var b strings.Builder
	b.WriteString("\n## 步骤\n\n")
	for i, s := range dr.Steps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, oneLine(s))
	}
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		for _, it := range items {
			fmt.Fprintf(&b, "- %s\n", oneLine(it))
		}
	}
	list("验收命令写法", dr.Acceptance)
	list("踩过的坑", dr.Pitfalls)
	d.Body = redact.String(b.String())
	return path, home.WriteFile(path, []byte(d.String()))
}

// MarkPromoted records the skill proposal made from a playbook.
func MarkPromoted(name, proposalID string) error {
	path := filepath.Join(Dir(), name+".md")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	d, err := fm.Parse(string(raw))
	if err != nil {
		return err
	}
	d.Set("promoted", proposalID)
	return home.WriteFile(path, []byte(d.String()))
}

// Score counts, per playbook, how the tasks that declared it ended.
func Score(tasks []*task.Task) map[string]Stats {
	out := map[string]Stats{}
	for _, t := range tasks {
		name := t.Playbook()
		if name == "" || task.IsEval(t.ID) {
			continue
		}
		s := out[name]
		s.Uses++
		s.Tasks = append(s.Tasks, t.ID)
		switch t.Status.State {
		case task.Done:
			s.Wins++
		case task.Failed:
			s.Fails++
		case task.Cancelled:
		default:
			s.Open++
		}
		out[name] = s
	}
	return out
}

// Catalog is one line per playbook for prompts.
func Catalog(pbs []*Playbook) string {
	var b strings.Builder
	for _, p := range pbs {
		fmt.Fprintf(&b, "- %s: %s — 适用：%s\n", p.Name, p.Title, p.When)
	}
	return b.String()
}

func merge(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
