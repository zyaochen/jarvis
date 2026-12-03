// Package schedule holds recurring work: schedules/<name>.md files that either
// hand a prompt to the director on a cron/interval, or run a cheap shell check
// and wake the director only when the check starts failing.
package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
)

// Schedule is one schedules/<name>.md.
type Schedule struct {
	Name    string
	Path    string
	Spec    *Spec
	Title   string
	Prompt  string // body: what the director should do when it fires
	Check   string // optional shell command; exit 0 = healthy
	Kind    string
	Gate    string
	Preset  string
	Workdir string
	Accept  []string
	Enabled bool
	Created time.Time
}

// State is what the tick remembers per schedule (state/schedules.json).
type State struct {
	LastFire string `json:"last_fire,omitempty"`
	LastExit *int   `json:"last_exit,omitempty"` // check schedules
	LastTask string `json:"last_task,omitempty"`
	LastNote string `json:"last_note,omitempty"`
	Fires    int    `json:"fires"`
}

var nameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Dir is where schedule files live.
func Dir() string { return home.Path("schedules") }

func statePath() string { return home.Path("state", "schedules.json") }

// MinTaskInterval keeps a prompt schedule from starting a director (and
// paying for it) more than once an hour; checks may run every tick.
const MinTaskInterval = time.Hour

// Add writes a new schedule file.
func Add(s Schedule) (string, error) {
	if !nameRe.MatchString(s.Name) {
		return "", fmt.Errorf("name %q must be kebab-case", s.Name)
	}
	if s.Prompt == "" && s.Check == "" {
		return "", errors.New("a schedule needs a prompt (after --), a --check command, or both")
	}
	if s.Prompt != "" && s.Check == "" && len(s.Accept) == 0 {
		return "", errors.New("a prompt schedule runs unattended, so it needs --accept: the verify gate is what makes its result trustworthy")
	}
	if err := validateInterval(s); err != nil {
		return "", err
	}
	path := filepath.Join(Dir(), s.Name+".md")
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("schedule %s exists; remove it first", s.Name)
	}
	d := fm.New()
	d.Set("name", s.Name)
	d.Set("title", s.Title)
	if s.Spec.Every > 0 {
		d.Set("every", s.Spec.Every.String())
	} else {
		d.Set("cron", s.Spec.Cron)
	}
	d.Set("check", s.Check)
	d.Set("kind", s.Kind)
	d.Set("gate", s.Gate)
	d.Set("preset", s.Preset)
	d.Set("workdir", s.Workdir)
	d.SetList("accept", s.Accept)
	d.Set("enabled", "true")
	d.Set("created", home.Stamp())
	d.Body = "\n" + strings.TrimSpace(s.Prompt) + "\n"
	return path, home.WriteFile(path, []byte(d.String()))
}

// validateInterval rejects prompt schedules that would fire more than hourly.
func validateInterval(s Schedule) error {
	if s.Prompt == "" || s.Check != "" {
		return nil
	}
	now := time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local) // any Monday
	a := s.Spec.Next(now)
	if b := s.Spec.Next(a); !a.IsZero() && !b.IsZero() && b.Sub(a) < MinTaskInterval {
		return fmt.Errorf("a prompt schedule may fire at most hourly (%s fires every %s); use --check for frequent polling", s.Spec, b.Sub(a))
	}
	return nil
}

// List loads every schedule, sorted by name.
func List() ([]*Schedule, error) {
	files, err := filepath.Glob(filepath.Join(Dir(), "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Schedule
	var errs []error
	for _, f := range files {
		s, err := load(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, s)
	}
	return out, errors.Join(errs...)
}

// Get loads one schedule by name.
func Get(name string) (*Schedule, error) {
	s, err := load(filepath.Join(Dir(), name+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no schedule %q", name)
	}
	return s, err
}

func load(path string) (*Schedule, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d, err := fm.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	spec, err := ParseSpec(d.Get("cron"), d.Get("every"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s := &Schedule{
		Name: strings.TrimSuffix(filepath.Base(path), ".md"), Path: path, Spec: spec,
		Title: d.Get("title"), Prompt: strings.TrimSpace(d.Body), Check: d.Get("check"),
		Kind: d.Get("kind"), Gate: d.Get("gate"), Preset: d.Get("preset"), Workdir: d.Get("workdir"),
		Accept: d.List("accept"), Enabled: d.Get("enabled") != "false",
	}
	if s.Title == "" {
		s.Title = s.Name
	}
	if c, err := time.Parse(time.RFC3339, d.Get("created")); err == nil {
		s.Created = c
	}
	return s, nil
}

// SetEnabled flips the enabled flag in the file.
func SetEnabled(name string, on bool) error {
	s, err := Get(name)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return err
	}
	d, err := fm.Parse(string(raw))
	if err != nil {
		return err
	}
	d.Set("enabled", fmt.Sprint(on))
	return home.WriteFile(s.Path, []byte(d.String()))
}

// Remove deletes a schedule and its remembered state.
func Remove(name string) error {
	s, err := Get(name)
	if err != nil {
		return err
	}
	if err := os.Remove(s.Path); err != nil {
		return err
	}
	return UpdateState(func(m map[string]State) { delete(m, name) })
}

// LoadState reads state/schedules.json.
func LoadState() (map[string]State, error) {
	m := map[string]State{}
	raw, err := os.ReadFile(statePath())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(raw, &m)
}

// UpdateState applies fn to the state file. Only the tick (which holds the
// tick lock) and the human's CLI write it.
func UpdateState(fn func(map[string]State)) error {
	m, err := LoadState()
	if err != nil {
		return err
	}
	fn(m)
	return home.WriteJSON(statePath(), m)
}

// Due reports whether s should fire at now: a fire time passed since the
// last fire (or since the schedule was created, so adding a weekly schedule
// on Wednesday does not fire Monday's slot right away). Missed slots while
// the machine slept collapse into one fire.
func (s *Schedule) Due(st State, now time.Time) bool {
	if !s.Enabled {
		return false
	}
	base := s.Created
	if t, err := time.Parse(time.RFC3339, st.LastFire); err == nil && t.After(base) {
		base = t
	}
	prev := s.Spec.Prev(now)
	return !prev.IsZero() && prev.After(base)
}
