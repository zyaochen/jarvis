package recall

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/zyaochen/jarvis/internal/home"
)

// Use is how often a file was returned by recall, and when last.
type Use struct {
	Count int    `json:"count"`
	Last  string `json:"last"`
}

type logLine struct {
	At    string   `json:"at"`
	Query string   `json:"query"`
	Paths []string `json:"paths"`
}

func logPath() string { return home.Path("state", "recall.jsonl") }

// Record appends one search to state/recall.jsonl. Sleep reads the counts to
// tell facts that earn their place from facts nobody ever needs.
func Record(query string, hits []Hit) error {
	l := logLine{At: home.Stamp(), Query: query}
	for _, h := range hits {
		l.Paths = append(l.Paths, h.Path)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath()), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Usage counts recall hits per path, and since is when the log starts (so
// "never recalled" means something only once the log is old enough).
func Usage() (out map[string]Use, since string, err error) {
	out = map[string]Use{}
	f, err := os.Open(logPath())
	if errors.Is(err, os.ErrNotExist) {
		return out, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if since == "" {
			since = l.At
		}
		for _, p := range l.Paths {
			u := out[p]
			u.Count++
			if l.At > u.Last {
				u.Last = l.At
			}
			out[p] = u
		}
	}
	return out, since, sc.Err()
}
