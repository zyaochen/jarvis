// Package memory applies fact changes from the nightly sleep to the shared
// Claude Code auto-memory directory. Every change is journaled with its
// before/after content so `jarvis fact revert <id>` can undo it exactly.
package memory

import (
	"encoding/json"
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
)

// Op is one proposed fact change.
//
// The consolidating model sees only the fact catalog, not fact bodies, so it
// may never replace existing text: update appends, and retire is only
// proposed (see Apply) until the human approves it.
type Op struct {
	Op          string   `json:"op"` // add | update (append) | retire
	Name        string   `json:"name"`
	File        string   `json:"file"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Body        string   `json:"body"`
	Reason      string   `json:"reason"`
	Evidence    []string `json:"evidence"`
}

// Entry is a journal record of an applied op.
type Entry struct {
	ID          string   `json:"id"`
	At          string   `json:"at"`
	Op          string   `json:"op"`
	File        string   `json:"file"`
	Before      string   `json:"before"`
	After       string   `json:"after"`
	IndexBefore string   `json:"index_before"`
	IndexAfter  string   `json:"index_after"`
	ArchivedTo  string   `json:"archived_to,omitempty"`
	Reason      string   `json:"reason"`
	Evidence    []string `json:"evidence,omitempty"`
	Reverted    bool     `json:"reverted,omitempty"`
}

var (
	slugRe   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	fileRe   = regexp.MustCompile(`^[a-z]+_[a-z0-9_]+\.md$`)
	types    = map[string]bool{"user": true, "feedback": true, "project": true, "reference": true}
	indexRef = func(file string) string { return "](" + file + ")" }
)

// JournalDir holds one JSON file per applied op.
func JournalDir() string { return home.Path("journal", "facts") }

// Apply validates and applies ops in order. Retire ops are not applied; they
// are returned for human review. Invalid ops are skipped and reported;
// applying stops at max ops.
func Apply(dir, date string, ops []Op, max int) ([]Entry, []Op, []error) {
	var done []Entry
	var review []Op
	var errs []error
	// Continue numbering after earlier runs for the same date, so a re-run
	// never overwrites an audit record.
	prior, err := filepath.Glob(filepath.Join(JournalDir(), date+"-*.json"))
	if err != nil {
		return nil, nil, []error{err}
	}
	for i, op := range ops {
		if op.Op == "retire" {
			if _, _, err := existing(dir, op.File); err != nil {
				errs = append(errs, fmt.Errorf("op %d (retire %s): %w", i, op.File, err))
				continue
			}
			review = append(review, op)
			continue
		}
		if len(done) >= max {
			errs = append(errs, fmt.Errorf("op %d (%s %s) skipped: nightly limit %d reached", i, op.Op, op.Name+op.File, max))
			continue
		}
		e, err := applyOne(dir, date, op)
		if err != nil {
			errs = append(errs, fmt.Errorf("op %d (%s %s): %w", i, op.Op, op.Name+op.File, err))
			continue
		}
		if err := journal(&e, fmt.Sprintf("%s-%02d-%s", date, len(prior)+len(done)+1, op.Op), op); err != nil {
			errs = append(errs, err)
			continue
		}
		done = append(done, e)
	}
	return done, review, errs
}

// ApplyApproved performs an op the human approved (a retire proposal).
func ApplyApproved(dir, id string, op Op) (Entry, error) {
	if op.Op != "retire" {
		return Entry{}, fmt.Errorf("only retire needs approval, got %q", op.Op)
	}
	e, err := retire(dir, op)
	if err != nil {
		return Entry{}, err
	}
	return e, journal(&e, id+"-retire", op)
}

func journal(e *Entry, id string, op Op) error {
	e.ID = id
	e.At = home.Stamp()
	e.Reason = redact.String(op.Reason)
	e.Evidence = op.Evidence
	return home.WriteJSON(filepath.Join(JournalDir(), e.ID+".json"), e)
}

func applyOne(dir, date string, op Op) (Entry, error) {
	switch op.Op {
	case "add":
		return add(dir, op)
	case "update":
		return update(dir, date, op)
	}
	return Entry{}, fmt.Errorf("unknown op %q", op.Op)
}

func add(dir string, op Op) (Entry, error) {
	if !slugRe.MatchString(op.Name) {
		return Entry{}, fmt.Errorf("name %q is not kebab-case", op.Name)
	}
	if !types[op.Type] {
		return Entry{}, fmt.Errorf("type %q must be user|feedback|project|reference", op.Type)
	}
	if strings.TrimSpace(op.Body) == "" || strings.TrimSpace(op.Description) == "" {
		return Entry{}, errors.New("description and body are required")
	}
	// Models often repeat the type in the slug ("feedback-x" -> feedback_x.md).
	file := op.Type + "_" + strings.ReplaceAll(strings.TrimPrefix(op.Name, op.Type+"-"), "-", "_") + ".md"
	path := filepath.Join(dir, file)
	if _, err := os.Stat(path); err == nil {
		return Entry{}, fmt.Errorf("%s already exists; use update", file)
	}
	after := render(op.Name, op.Description, op.Type, op.Body)
	line := indexLine(op, file)
	idxBefore, idxAfter, err := editIndex(dir, file, line)
	if err != nil {
		return Entry{}, err
	}
	if err := home.WriteFile(path, []byte(after)); err != nil {
		return Entry{}, err
	}
	return Entry{Op: "add", File: file, After: after, IndexBefore: idxBefore, IndexAfter: idxAfter}, writeIndex(dir, idxAfter)
}

// update appends a dated paragraph to an existing fact. The description and
// existing body are kept byte for byte.
func update(dir, date string, op Op) (Entry, error) {
	path, before, err := existing(dir, op.File)
	if err != nil {
		return Entry{}, err
	}
	add := strings.TrimSpace(redact.String(op.Body))
	if add == "" {
		return Entry{}, errors.New("body (the text to append) is required")
	}
	if strings.Contains(before, add) {
		return Entry{}, errors.New("text to append is already in the fact")
	}
	after := strings.TrimRight(before, "\n") + "\n\n<!-- jarvis-sleep " + date + " -->\n" + add + "\n"
	if err := home.WriteFile(path, []byte(after)); err != nil {
		return Entry{}, err
	}
	return Entry{Op: "update", File: op.File, Before: before, After: after}, nil
}

func retire(dir string, op Op) (Entry, error) {
	path, before, err := existing(dir, op.File)
	if err != nil {
		return Entry{}, err
	}
	idxBefore, idxAfter, err := editIndex(dir, op.File, "")
	if err != nil {
		return Entry{}, err
	}
	archived := home.Path("archive", "facts", home.Now().Format("2006-01-02"), op.File)
	if err := home.WriteFile(archived, []byte(before)); err != nil {
		return Entry{}, err
	}
	if err := os.Remove(path); err != nil {
		return Entry{}, err
	}
	return Entry{Op: "retire", File: op.File, Before: before, IndexBefore: idxBefore, IndexAfter: idxAfter, ArchivedTo: archived}, writeIndex(dir, idxAfter)
}

func existing(dir, file string) (string, string, error) {
	if !fileRe.MatchString(file) {
		return "", "", fmt.Errorf("file %q is not a memory file name", file)
	}
	path := filepath.Join(dir, file)
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	return path, string(raw), nil
}

func render(name, desc, typ, body string) string {
	d := fm.New()
	d.Set("name", name)
	d.Set("description", redact.String(desc))
	d.Set("metadata.type", typ)
	d.Set("metadata.source", "jarvis-sleep")
	d.Body = "\n" + strings.TrimSpace(redact.String(body)) + "\n"
	return d.String()
}

func indexLine(op Op, file string) string {
	title := strings.TrimSpace(op.Title)
	if title == "" {
		title = op.Name
	}
	return fmt.Sprintf("- [%s](%s) — %s", oneLine(title), file, oneLine(redact.String(op.Description)))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// editIndex returns MEMORY.md before and after replacing (or adding, or
// removing when line == "") the entry that links to file.
func editIndex(dir, file, line string) (string, string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "MEMORY.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	before := string(raw)
	lines := strings.Split(strings.TrimRight(before, "\n"), "\n")
	var out []string
	replaced := false
	for _, l := range lines {
		if strings.Contains(l, indexRef(file)) {
			if line != "" && !replaced {
				out = append(out, line)
			}
			replaced = true
			continue
		}
		if l != "" || len(out) > 0 {
			out = append(out, l)
		}
	}
	if !replaced && line != "" {
		out = append(out, line)
	}
	return before, strings.Join(out, "\n") + "\n", nil
}

func writeIndex(dir, content string) error {
	return home.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte(content))
}

// Log lists journal entries, newest first.
func Log() ([]Entry, error) {
	files, err := filepath.Glob(filepath.Join(JournalDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Revert undoes one journaled op. It refuses when the fact was edited
// after the op, so a later human edit is never clobbered.
func Revert(dir, id string) error {
	path := filepath.Join(JournalDir(), id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if e.Reverted {
		return fmt.Errorf("%s already reverted", id)
	}
	factPath := filepath.Join(dir, e.File)
	current, err := os.ReadFile(factPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if string(current) != e.After {
		return fmt.Errorf("%s changed since %s; revert by hand (before content is in %s)", e.File, id, path)
	}
	if e.Before == "" {
		err = os.Remove(factPath)
	} else {
		err = home.WriteFile(factPath, []byte(e.Before))
	}
	if err != nil {
		return err
	}
	if err := restoreIndexLine(dir, e); err != nil {
		return err
	}
	e.Reverted = true
	return home.WriteJSON(path, e)
}

func restoreIndexLine(dir string, e Entry) error {
	if e.IndexBefore == "" && e.IndexAfter == "" {
		return nil
	}
	old := ""
	for _, l := range strings.Split(e.IndexBefore, "\n") {
		if strings.Contains(l, indexRef(e.File)) {
			old = l
		}
	}
	_, after, err := editIndex(dir, e.File, old)
	if err != nil {
		return err
	}
	return writeIndex(dir, after)
}

// Catalog summarizes existing facts for the consolidation prompt.
func Catalog(dir string) (string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, f := range files {
		if filepath.Base(f) == "MEMORY.md" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		d, err := fm.Parse(string(raw))
		if err != nil {
			fmt.Fprintf(&b, "- %s (unparseable frontmatter)\n", filepath.Base(f))
			continue
		}
		typ := d.Get("metadata.type")
		if typ == "" {
			typ = d.Get("type")
		}
		fmt.Fprintf(&b, "- %s [%s] %s — %s\n", filepath.Base(f), typ, d.Get("name"), d.Get("description"))
	}
	return b.String(), nil
}
