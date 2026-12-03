// Package recall searches what Jarvis already knows: memory facts, the
// profile, nightly episodes and past tasks. Files are the source of truth;
// the index is built per query (thousands of small files scan in well under
// a second), so nothing can drift out of sync.
package recall

import (
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

// Hit is one search result.
type Hit struct {
	Kind    string  `json:"kind"`
	Path    string  `json:"path"`
	Title   string  `json:"title"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score"`
}

type doc struct {
	kind, path, title, text string
	terms                   map[string]int
}

// Sources lists the directories searched per kind.
func Sources(cfg home.Config) map[string][]string {
	return map[string][]string{
		"fact":    {cfg.MemoryDir},
		"profile": {home.Path("PROFILE.md")},
		"episode": {home.Path("episodes")},
		"task":    {home.Path("tasks")},
	}
}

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
	for _, d := range docs {
		for t := range q {
			if d.terms[t] > 0 {
				df[t]++
			}
		}
	}
	var hits []Hit
	for _, d := range docs {
		s := score(d, q, df, len(docs))
		if s > 0 {
			hits = append(hits, Hit{Kind: d.kind, Path: d.path, Title: d.title, Snippet: snippet(d.text, q), Score: math.Round(s*100) / 100})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func score(d doc, q map[string]int, df map[string]int, n int) float64 {
	s, matched := 0.0, 0
	title := Terms(d.title)
	for t := range q {
		tf := d.terms[t]
		if tf == 0 {
			continue
		}
		matched++
		idf := math.Log(1 + float64(n)/float64(1+df[t]))
		s += idf * (1 + math.Log(float64(tf)))
		if title[t] > 0 {
			s += 2 * idf
		}
	}
	// Reward covering more of the query over repeating one term.
	return s * float64(matched) / float64(len(q))
}

func load(cfg home.Config, only string) ([]doc, error) {
	var docs []doc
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
					if e.Name() == "runs" || e.Name() == "work" || strings.HasPrefix(e.Name(), ".") || kind == "task" && task.IsEval(e.Name()) {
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
				text := string(raw)
				docs = append(docs, doc{kind: kind, path: path, title: titleOf(text, e.Name()), text: text, terms: Terms(text)})
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return docs, nil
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
