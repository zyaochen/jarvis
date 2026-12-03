// Package proposal holds changes the nightly sleep suggests but may not make
// on its own: PROFILE.md edits, skill work and retiring a memory fact. The
// human applies or rejects.
package proposal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/task"
)

// Proposal kinds.
const (
	Profile = "profile"
	Skill   = "skill"
	Fact    = "fact" // retire a memory fact
)

// Proposal is one file under proposals/<date>/.
type Proposal struct {
	ID      string
	Path    string
	Kind    string
	Status  string
	Title   string
	Section string // profile: target section heading
	Skill   string // skill: skill name
	Body    string
	doc     *fm.Doc
}

// Input is what sleep hands over.
type Input struct {
	Kind     string
	Title    string
	Section  string
	Skill    string
	Text     string // profile: bullet text to add; skill: what to build/change
	Reason   string
	Evidence []string
	Op       *memory.Op // fact: the op to perform on approval
}

// Root is the proposals directory.
func Root() string { return home.Path("proposals") }

// Write stores new proposals for date and returns their ids.
func Write(date string, items []Input) ([]string, error) {
	dir := filepath.Join(Root(), date)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	existing, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	n := len(existing)
	var ids []string
	for _, in := range items {
		if in.Kind != Profile && in.Kind != Skill && !(in.Kind == Fact && in.Op != nil) {
			return ids, fmt.Errorf("unknown proposal kind %q", in.Kind)
		}
		n++
		id := fmt.Sprintf("%s-%02d", date, n)
		d := fm.New()
		d.Set("id", id)
		d.Set("kind", in.Kind)
		d.Set("status", "pending")
		d.Set("title", redact.String(in.Title))
		d.Set("section", in.Section)
		d.Set("skill", in.Skill)
		d.SetList("evidence", in.Evidence)
		d.Body = fmt.Sprintf("\n## Proposal\n\n%s\n\n## Why\n\n%s\n", redact.String(in.Text), redact.String(in.Reason))
		if in.Op != nil {
			raw, err := json.Marshal(in.Op)
			if err != nil {
				return ids, err
			}
			d.Set("op", string(raw))
		}
		name := fmt.Sprintf("%02d-%s.md", n, task.Slugify(in.Title))
		if err := home.WriteFile(filepath.Join(dir, name), []byte(d.String())); err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// List returns proposals, optionally filtered by status, oldest first.
func List(status string) ([]*Proposal, error) {
	var out []*Proposal
	err := filepath.WalkDir(Root(), func(path string, e os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if e.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		p, err := load(path)
		if err != nil {
			return err
		}
		if status == "" || p.Status == status {
			out = append(out, p)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

func load(path string) (*Proposal, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d, err := fm.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &Proposal{ID: d.Get("id"), Path: path, Kind: d.Get("kind"), Status: d.Get("status"), Title: d.Get("title"),
		Section: d.Get("section"), Skill: d.Get("skill"), Body: d.Body, doc: d}, nil
}

// Get finds a proposal by id.
func Get(id string) (*Proposal, error) {
	all, err := List("")
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no proposal %q", id)
}

// Text is the proposed change (the "## Proposal" section).
func (p *Proposal) Text() string {
	_, after, ok := strings.Cut(p.Body, "## Proposal\n")
	if !ok {
		return strings.TrimSpace(p.Body)
	}
	before, _, _ := strings.Cut(after, "\n## Why")
	return strings.TrimSpace(before)
}

func (p *Proposal) setStatus(status, note string) error {
	p.doc.Set("status", status)
	if note != "" {
		p.doc.Set("resolution", note)
	}
	p.Status = status
	return home.WriteFile(p.Path, []byte(p.doc.String()))
}

// Apply performs a pending proposal. Profile proposals edit PROFILE.md;
// skill proposals become a G2 task for the director, because a skill
// change needs its own tests and verification; fact proposals retire a
// memory fact in memDir (journaled, revertible).
func Apply(id, memDir string) (string, error) {
	p, err := Get(id)
	if err != nil {
		return "", err
	}
	if p.Status != "pending" {
		return "", fmt.Errorf("proposal %s is %s", id, p.Status)
	}
	switch p.Kind {
	case Profile:
		if err := AppendProfile(p.Section, p.Text()); err != nil {
			return "", err
		}
		return "PROFILE.md updated", p.setStatus("applied", "")
	case Skill:
		t, err := task.New(task.NewOpts{
			Slug: "skill " + p.Skill, Title: "Skill: " + p.Title, Kind: "skill", Gate: "G2",
			Goal:       p.Text() + "\n\n(from proposal " + p.ID + ")",
			Boundaries: "Change only the named skill; keep its existing tests green; add a test or eval for the new behaviour; edit in a worktree (`jarvis task worktree`), never the live checkout.",
		})
		if err != nil {
			return "", err
		}
		return "created task " + t.ID, p.setStatus("applied", "task "+t.ID)
	case Fact:
		var op memory.Op
		if err := json.Unmarshal([]byte(p.doc.Get("op")), &op); err != nil {
			return "", fmt.Errorf("proposal %s: bad op: %w", id, err)
		}
		e, err := memory.ApplyApproved(memDir, id, op)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s (journal %s; undo with jarvis fact revert %s)", e.Op, e.File, e.ID, e.ID), p.setStatus("applied", "journal "+e.ID)
	}
	return "", fmt.Errorf("unknown kind %q", p.Kind)
}

// Expire marks pending proposals filed more than ttlDays before now as
// expired: the human let them sit, which is an answer too. Sleep treats them
// like rejections and does not propose them again. ttlDays <= 0 disables.
func Expire(ttlDays int, now time.Time) ([]string, error) {
	if ttlDays <= 0 {
		return nil, nil
	}
	pending, err := List("pending")
	if err != nil {
		return nil, err
	}
	cutoff := now.AddDate(0, 0, -ttlDays).Format("2006-01-02")
	var ids []string
	for _, p := range pending {
		if len(p.ID) < 10 || p.ID[:10] >= cutoff {
			continue
		}
		if err := p.setStatus("expired", fmt.Sprintf("pending more than %d days", ttlDays)); err != nil {
			return ids, err
		}
		ids = append(ids, p.ID)
	}
	return ids, nil
}

// Reject marks a proposal rejected with a reason sleep will see next time.
func Reject(id, reason string) error {
	p, err := Get(id)
	if err != nil {
		return err
	}
	if p.Status != "pending" {
		return fmt.Errorf("proposal %s is %s", id, p.Status)
	}
	if strings.TrimSpace(reason) == "" {
		return errors.New("--reason is required (sleep learns from it)")
	}
	return p.setStatus("rejected", reason)
}

// AppendProfile adds a bullet under "## <section>" in PROFILE.md.
func AppendProfile(section, text string) error {
	if strings.TrimSpace(section) == "" {
		section = "Learned"
	}
	path := home.Path("PROFILE.md")
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	bullet := "- " + strings.Join(strings.Fields(text), " ") + "\n"
	return home.WriteFile(path, []byte(insertUnder(string(raw), "## "+section, bullet)))
}

func insertUnder(doc, heading, bullet string) string {
	lines := strings.SplitAfter(doc, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == heading {
			start = i
			break
		}
	}
	if start < 0 {
		if doc != "" && !strings.HasSuffix(doc, "\n") {
			doc += "\n"
		}
		return doc + "\n" + heading + "\n\n" + bullet
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	// Insert after the last non-blank line of the section.
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	out := append([]string{}, lines[:at]...)
	out = append(out, bullet)
	out = append(out, lines[at:]...)
	return strings.Join(out, "")
}
