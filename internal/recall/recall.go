// Package recall searches what Jarvis already knows: memory facts, the
// profile, nightly episodes and past tasks. Files are the source of truth;
// the index is built per query (thousands of small files scan in well under
// a second), so nothing can drift out of sync.
package recall

import (
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

// Hit is one search result.
type Hit struct {
	Kind       string  `json:"kind"`
	Path       string  `json:"path"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score"`
	Superseded string  `json:"superseded_by,omitempty"` // a fact replaced by a newer one
}

type doc struct {
	kind, path, title, text string
	terms                   map[string]int
	length                  int // tokens, for BM25 length normalisation
	modified                time.Time
	superseded              string
}

// Sources lists the directories searched per kind.
func Sources(cfg home.Config) map[string][]string {
	return map[string][]string{
		"fact":     {cfg.MemoryDir},
		"profile":  {home.Path("PROFILE.md")},
		"episode":  {home.Path("episodes")},
		"task":     {home.Path("tasks")},
		"playbook": {home.Path("playbooks")},
	}
}

// Ranking knobs. BM25 with the usual k1/b; title terms count three times;
// dated kinds (episodes, tasks) lose up to 30% of their score with a 30-day
// half-life, curated kinds (facts, profile, playbooks) do not decay; a
// superseded fact keeps a fifth of its score so the newer one wins.
const (
	k1, b          = 1.2, 0.75
	titleWeight    = 3
	halfLifeDays   = 30.0
	decayShare     = 0.3
	supersededKeep = 0.2
	nearDuplicate  = 0.8 // Jaccard of term sets above which a lower hit is dropped
)

var dated = map[string]bool{"episode": true, "task": true}

// Search returns the best hits for query, optionally limited to one kind.
func Search(cfg home.Config, query, kind string, limit int) ([]Hit, error) {
	q := Terms(query)
	if len(q) == 0 {
		return nil, nil
	}
	docs, err := load(cfg, kind)
	if err != nil {
		return nil, err
	}
	df := map[string]int{}
	total := 0
	for _, d := range docs {
		total += d.length
		for t := range q {
			if d.terms[t] > 0 {
				df[t]++
			}
		}
	}
	avg := 1.0
	if len(docs) > 0 {
		avg = math.Max(1, float64(total)/float64(len(docs)))
	}
	now := home.Now()
	type scored struct {
		d *doc
		s float64
	}
	var ranked []scored
	for i := range docs {
		d := &docs[i]
		s := bm25(d, q, df, len(docs), avg)
		if s <= 0 {
			continue
		}
		if dated[d.kind] && !d.modified.IsZero() {
			age := now.Sub(d.modified).Hours() / 24
			s *= 1 - decayShare + decayShare*math.Exp2(-math.Max(0, age)/halfLifeDays)
		}
		if d.superseded != "" {
			s *= supersededKeep
		}
		ranked = append(ranked, scored{d, s})
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].s > ranked[j].s })
	var hits []Hit
	var kept []*doc
	seenTask := map[string]bool{}
	for _, r := range ranked {
		if limit > 0 && len(hits) >= limit {
			break
		}
		// One hit per task directory (TASK.md and PLAN.md say the same thing).
		if r.d.kind == "task" {
			dir := filepath.Dir(r.d.path)
			if seenTask[dir] {
				continue
			}
			seenTask[dir] = true
		}
		if dupOf(r.d, kept) {
			continue
		}
		kept = append(kept, r.d)
		hits = append(hits, Hit{Kind: r.d.kind, Path: r.d.path, Title: r.d.title, Snippet: snippet(r.d.text, q),
			Score: math.Round(r.s*100) / 100, Superseded: r.d.superseded})
	}
	return hits, nil
}

func bm25(d *doc, q, df map[string]int, n int, avg float64) float64 {
	s, matched := 0.0, 0
	norm := k1 * (1 - b + b*float64(d.length)/avg)
	for t := range q {
		tf := float64(d.terms[t])
		if tf == 0 {
			continue
		}
		matched++
		idf := math.Log(1 + (float64(n)-float64(df[t])+0.5)/(float64(df[t])+0.5))
		s += idf * tf * (k1 + 1) / (tf + norm)
	}
	// Reward covering more of the query over repeating one term.
	return s * float64(matched) / float64(len(q))
}

func dupOf(d *doc, kept []*doc) bool {
	for _, k := range kept {
		inter, union := 0, len(k.terms)
		for t := range d.terms {
			if k.terms[t] > 0 {
				inter++
			} else {
				union++
			}
		}
		if union > 0 && float64(inter)/float64(union) >= nearDuplicate {
			return true
		}
	}
	return false
}

func load(cfg home.Config, only string) ([]doc, error) {
	var docs []doc
	held := heldOut()
	for kind, roots := range Sources(cfg) {
		if only != "" && only != kind {
			continue
		}
		for _, root := range roots {
			err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
				if err != nil {
					if os.IsNotExist(err) {
						return nil
					}
					return err
				}
				if e.IsDir() {
					if e.Name() == "runs" || e.Name() == "work" || strings.HasPrefix(e.Name(), ".") || kind == "task" && (task.IsEval(e.Name()) || held[e.Name()]) {
						return filepath.SkipDir
					}
					return nil
				}
				if !wanted(kind, e.Name()) {
					return nil
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if mentions(string(raw), held) {
					return nil
				}
				docs = append(docs, newDoc(kind, path, string(raw), e))
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].path < docs[j].path }) // stable ties
	return docs, nil
}

// heldOut is, inside an eval run, the set of tasks eval cases were captured
// from. Their task dirs, and any episode, playbook or fact naming them, are
// hidden so the director cannot copy the answer it gave the first time.
func heldOut() map[string]bool {
	if os.Getenv(task.HeldOutEnv) == "" {
		return nil
	}
	files, _ := filepath.Glob(home.Path("evals", "captured", "*.json")) //nolint:errcheck // pattern is static
	held := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var c struct {
			FromTask string `json:"from_task"`
		}
		if json.Unmarshal(raw, &c) == nil && c.FromTask != "" {
			held[c.FromTask] = true
		}
	}
	return held
}

func mentions(text string, held map[string]bool) bool {
	for id := range held {
		if strings.Contains(text, id) {
			return true
		}
	}
	return false
}

func newDoc(kind, path, text string, e fs.DirEntry) doc {
	d := doc{kind: kind, path: path, title: titleOf(text, e.Name()), text: text, terms: Terms(text)}
	for t, n := range Terms(d.title) {
		d.terms[t] += n * (titleWeight - 1)
	}
	for _, n := range d.terms {
		d.length += n
	}
	if info, err := e.Info(); err == nil {
		d.modified = info.ModTime()
	}
	if kind == "fact" {
		if f, err := fm.Parse(text); err == nil {
			d.superseded = f.Get("metadata.superseded_by")
		}
	}
	return d
}

func wanted(kind, name string) bool {
	switch kind {
	case "task":
		return name == "TASK.md" || name == "PLAN.md"
	case "fact":
		return strings.HasSuffix(name, ".md") && name != "MEMORY.md"
	}
	return strings.HasSuffix(name, ".md")
}

func titleOf(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		for _, key := range []string{"title:", "description:", "# "} {
			if strings.HasPrefix(l, key) {
				return strings.TrimSpace(strings.TrimPrefix(l, key))
			}
		}
	}
	return fallback
}

// Terms tokenizes into lowercase ASCII words and CJK bigrams.
func Terms(s string) map[string]int {
	out := map[string]int{}
	var word []rune
	var han []rune
	flushWord := func() {
		if len(word) >= 2 {
			out[string(word)]++
		}
		word = word[:0]
	}
	flushHan := func() {
		if len(han) == 1 {
			out[string(han)]++
		}
		for i := 0; i+1 < len(han); i++ {
			out[string(han[i:i+2])]++
		}
		han = han[:0]
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			flushHan()
			word = append(word, r)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	return out
}

func snippet(text string, q map[string]int) string {
	best, bestN := "", 0
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || l == "---" {
			continue
		}
		n := 0
		lt := Terms(l)
		for t := range q {
			if lt[t] > 0 {
				n++
			}
		}
		if n > bestN {
			best, bestN = l, n
		}
	}
	r := []rune(best)
	if len(r) > 160 {
		best = string(r[:160]) + "…"
	}
	return best
}
