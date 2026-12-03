// Package board serves a read-only local page over the ledger: what waits
// for the human, what runs, what is scheduled, what it cost. It has no write
// endpoints; every action it suggests is a terminal command to copy.
package board

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/playbook"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/report"
	"github.com/zyaochen/jarvis/internal/schedule"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/tick"
)

//go:embed templates/*.html
var files embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"money": func(f float64) string { return fmt.Sprintf("$%.2f", f) },
	"ago":   ago,
	"short": func(s string, n int) string {
		s = strings.Join(strings.Fields(s), " ")
		if r := []rune(s); len(r) > n {
			return string(r[:n]) + "…"
		}
		return s
	},
}).ParseFS(files, "templates/*.html"))

// Row is one task line.
type Row struct {
	ID, Title, State, Kind, Source, Note, Updated string
	Cost                                          float64
	Tokens                                        int
	Running                                       bool
}

// Sched is one schedule line.
type Sched struct {
	Name, Title, Spec, What, Next, Last string
	Enabled                             bool
}

// Play is one playbook line.
type Play struct {
	Name, Title, When string
	Uses, Wins, Fails int
	Promoted          string
}

// Snapshot is everything the main page shows.
type Snapshot struct {
	At        string
	Waiting   []Row
	Active    []Row
	Recent    []Row
	Schedules []Sched
	Proposals []*proposal.Proposal
	Playbooks []Play
	Week      report.Metrics
	LastSleep string
	Sleep     string // SUMMARY.md of the last night
	Problems  []string
}

// Take reads the ledger now.
func Take() Snapshot {
	s := Snapshot{At: home.Now().Format("2006-01-02 15:04")}
	running := map[string]bool{}
	for _, id := range tick.Running() {
		running[id] = true
	}
	tasks, err := task.List()
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
	}
	var closed []Row
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		if task.IsEval(t.ID) {
			continue
		}
		r := row(t, running[t.ID])
		switch {
		case t.Status.State == task.AwaitingHuman:
			s.Waiting = append(s.Waiting, r)
		case t.IsOpen():
			s.Active = append(s.Active, r)
		default:
			closed = append(closed, r)
		}
	}
	sort.SliceStable(closed, func(i, j int) bool { return closed[i].Updated > closed[j].Updated })
	if len(closed) > 12 {
		closed = closed[:12]
	}
	s.Recent = closed
	s.Schedules, err = schedules()
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
	}
	if s.Proposals, err = proposal.List("pending"); err != nil {
		s.Problems = append(s.Problems, err.Error())
	}
	pbs, err := playbook.List()
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
	}
	scores := playbook.Score(tasks)
	for _, p := range pbs {
		sc := scores[p.Name]
		s.Playbooks = append(s.Playbooks, Play{Name: p.Name, Title: p.Title, When: p.When, Uses: sc.Uses, Wins: sc.Wins, Fails: sc.Fails, Promoted: p.Promoted})
	}
	if s.Week, err = report.Compute(7, false); err != nil {
		s.Problems = append(s.Problems, err.Error())
	}
	s.LastSleep, s.Sleep = lastSleep()
	return s
}

func row(t *task.Task, running bool) Row {
	r := Row{ID: t.ID, Title: t.Title(), State: t.Status.State, Kind: t.Kind(), Source: t.Source(), Updated: t.Status.Updated, Running: running}
	for _, run := range t.Status.Runs {
		r.Cost += run.CostUSD
		r.Tokens += run.TokensIn + run.TokensOut
	}
	if n := len(t.Status.Notes); n > 0 {
		r.Note = t.Status.Notes[n-1].Text
	}
	if !t.IsOpen() {
		r.Note = t.Status.Summary
	}
	return r
}

func schedules() ([]Sched, error) {
	all, err := schedule.List()
	states, serr := schedule.LoadState()
	if serr != nil {
		return nil, errors.Join(err, serr)
	}
	now := home.Now()
	var out []Sched
	for _, sc := range all {
		st := states[sc.Name]
		what := "prompt"
		if sc.Check != "" {
			what = "check"
		}
		last := st.LastFire
		if st.LastExit != nil {
			last += fmt.Sprintf(" exit=%d", *st.LastExit)
		}
		if st.LastTask != "" {
			last += " → " + st.LastTask
		}
		out = append(out, Sched{Name: sc.Name, Title: sc.Title, Spec: sc.Spec.String(), What: what, Enabled: sc.Enabled,
			Next: sc.Spec.Next(now).Format("01-02 15:04"), Last: last})
	}
	return out, err
}

func lastSleep() (string, string) {
	entries, err := os.ReadDir(home.Path("episodes"))
	if err != nil {
		return "", ""
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if !entries[i].IsDir() {
			continue
		}
		raw, err := os.ReadFile(home.Path("episodes", entries[i].Name(), "SUMMARY.md"))
		if err == nil {
			return entries[i].Name(), string(raw)
		}
	}
	return "", ""
}

// Detail is the task page.
type Detail struct {
	T        *task.Task
	Contract string
	Plan     string
	Cost     float64
	Tokens   int
	Running  bool
}

// Handler serves the board. It only reads.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		render(w, "index.html", Take())
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(Take()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /task/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		// Only exact task directory names: no prefixes, no paths.
		if id == "" || strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(filepath.Join(task.Root(), id, "STATUS.json")); err != nil {
			http.NotFound(w, r)
			return
		}
		t, err := task.Load(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d := Detail{T: t}
		for _, run := range t.Status.Runs {
			d.Cost += run.CostUSD
			d.Tokens += run.TokensIn + run.TokensOut
		}
		for _, id := range tick.Running() {
			d.Running = d.Running || id == t.ID
		}
		for name, dst := range map[string]*string{"TASK.md": &d.Contract, "PLAN.md": &d.Plan} {
			if raw, err := os.ReadFile(filepath.Join(t.Dir, name)); err == nil {
				*dst = string(raw)
			}
		}
		render(w, "task.html", d)
	})
	return securityHeaders(mux)
}

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// securityHeaders: no scripts, no framing, no outside resources, and only
// loopback Host headers (a page elsewhere cannot DNS-rebind onto the board).
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

func ago(stamp string) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return stamp
	}
	d := home.Now().Sub(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	}
	return fmt.Sprintf("%d 天前", int(d.Hours()/24))
}
