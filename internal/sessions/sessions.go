// Package sessions finds the day's Claude Code and Codex transcripts and
// condenses each into the human-readable thread: what the user asked, what
// the agent said, which tools it used. Tool output is dropped.
package sessions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/task"
)

// Session is one transcript selected for the debrief.
type Session struct {
	Client  string `json:"client"` // claude | codex
	Path    string `json:"path"`
	Project string `json:"project"`
	Cwd     string `json:"cwd"`
	Title   string `json:"title"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
	Text    string `json:"-"` // condensed, redacted
}

// Filter controls selection.
type Filter struct {
	Day          time.Time // local calendar day
	MinBytes     int64
	SkipPrefixes []string // claude project dir prefixes (e.g. -private-tmp)
	Processed    map[string]int64
	MaxChars     int
	ClaudeRoot   string
	CodexRoot    string
}

// Collect returns the day's sessions, largest first, condensed.
func Collect(f Filter) ([]Session, error) {
	start := time.Date(f.Day.Year(), f.Day.Month(), f.Day.Day(), 0, 0, 0, 0, f.Day.Location())
	end := start.AddDate(0, 0, 1)
	var out []Session
	claude, err := claudeFiles(f, start, end)
	if err != nil {
		return nil, err
	}
	codex, err := codexFiles(f, start, end)
	if err != nil {
		return nil, err
	}
	for _, s := range append(claude, codex...) {
		cond := condenseClaude
		if s.Client == "codex" {
			cond = condenseCodex
		}
		text, cwd, title, err := cond(s.Path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Path, err)
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if s.Cwd == "" {
			s.Cwd = cwd
		}
		if isEval(s.Cwd, text) {
			continue
		}
		s.Title = title
		s.Text = redact.String(clip(text, f.MaxChars))
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Size > out[j].Size })
	return out, nil
}

func fresh(f Filter, path string, size int64) bool {
	prev, seen := f.Processed[path]
	return !seen || size-prev >= f.MinBytes
}

func claudeFiles(f Filter, start, end time.Time) ([]Session, error) {
	dirs, err := os.ReadDir(f.ClaudeRoot)
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, d := range dirs {
		if !d.IsDir() || hasPrefix(d.Name(), f.SkipPrefixes) {
			continue
		}
		files, err := filepath.Glob(filepath.Join(f.ClaudeRoot, d.Name(), "*.jsonl"))
		if err != nil {
			return nil, err
		}
		for _, p := range files {
			info, err := os.Stat(p)
			if err != nil {
				return nil, err
			}
			if info.Size() < f.MinBytes || info.ModTime().Before(start) || !info.ModTime().Before(end) || !fresh(f, p, info.Size()) {
				continue
			}
			out = append(out, Session{Client: "claude", Path: p, Project: d.Name(), Size: info.Size(), ModTime: info.ModTime().Format(time.RFC3339)})
		}
	}
	return out, nil
}

func codexFiles(f Filter, start, end time.Time) ([]Session, error) {
	var out []Session
	err := filepath.WalkDir(f.CodexRoot, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if e.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Size() < f.MinBytes || info.ModTime().Before(start) || !info.ModTime().Before(end) || !fresh(f, p, info.Size()) {
			return nil
		}
		out = append(out, Session{Client: "codex", Path: p, Project: "codex", Size: info.Size(), ModTime: info.ModTime().Format(time.RFC3339)})
		return nil
	})
	return out, err
}

// isEval spots eval replays: their workers run inside tasks/eval-*, and the
// director's first prompt opens with the eval marker.
func isEval(cwd, text string) bool {
	return task.InEvalWorkdir(cwd) || strings.HasPrefix(text, "USER: "+task.EvalMarker)
}

func hasPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

var reminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// noise marks user-role text that the harness injected, not the human.
func noise(s string) bool {
	t := strings.TrimSpace(s)
	for _, p := range []string{"<local-command", "<command-name>", "<command-message>", "<environment_context>", "<user_instructions>", "# AGENTS.md", "Caveat: The messages below", "<task-notification>", "[Request interrupted"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return t == ""
}

type claudeLine struct {
	Type      string `json:"type"`
	Cwd       string `json:"cwd"`
	IsMeta    bool   `json:"isMeta"`
	Sidechain bool   `json:"isSidechain"`
	AITitle   string `json:"aiTitle"`
	Message   struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type  string         `json:"type"`
	Text  string         `json:"text"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

func condenseClaude(path string) (text, cwd, title string, err error) {
	var b strings.Builder
	err = eachLine(path, func(raw []byte) {
		var l claudeLine
		if json.Unmarshal(raw, &l) != nil {
			return
		}
		if l.Cwd != "" && cwd == "" {
			cwd = l.Cwd
		}
		if l.AITitle != "" {
			title = l.AITitle
		}
		if l.IsMeta || l.Sidechain || (l.Type != "user" && l.Type != "assistant") {
			return
		}
		var s string
		if json.Unmarshal(l.Message.Content, &s) == nil {
			addTurn(&b, l.Type, s)
			return
		}
		var blocks []block
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, bl := range blocks {
			switch bl.Type {
			case "text":
				addTurn(&b, l.Type, bl.Text)
			case "tool_use":
				fmt.Fprintf(&b, "  [tool %s] %s\n", bl.Name, toolArg(bl.Input))
			}
		}
	})
	return b.String(), cwd, title, err
}

func addTurn(b *strings.Builder, role, s string) {
	s = strings.TrimSpace(reminderRe.ReplaceAllString(s, ""))
	if role == "user" && noise(s) || s == "" {
		return
	}
	limit := 1500
	label := "AGENT"
	if role == "user" {
		limit, label = 2500, "USER"
	}
	fmt.Fprintf(b, "%s: %s\n", label, clip(s, limit))
}

func toolArg(in map[string]any) string {
	for _, k := range []string{"command", "file_path", "pattern", "url", "query", "description", "prompt"} {
		if v, ok := in[k].(string); ok && v != "" {
			return clip(strings.Join(strings.Fields(v), " "), 160)
		}
	}
	return ""
}

type codexLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Cwd     string `json:"cwd"`
		Name    string `json:"name"`
		Args    string `json:"arguments"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"payload"`
}

func condenseCodex(path string) (text, cwd, title string, err error) {
	var b strings.Builder
	err = eachLine(path, func(raw []byte) {
		var l codexLine
		if json.Unmarshal(raw, &l) != nil {
			return
		}
		p := l.Payload
		switch {
		case l.Type == "session_meta" || l.Type == "turn_context":
			if cwd == "" {
				cwd = p.Cwd
			}
		case l.Type == "response_item" && p.Type == "message" && (p.Role == "user" || p.Role == "assistant"):
			for _, c := range p.Content {
				if p.Role == "user" && title == "" && !noise(c.Text) {
					title = clip(strings.Join(strings.Fields(c.Text), " "), 60)
				}
				addTurn(&b, p.Role, c.Text)
			}
		case l.Type == "response_item" && p.Type == "function_call":
			fmt.Fprintf(&b, "  [tool %s] %s\n", p.Name, clip(strings.Join(strings.Fields(p.Args), " "), 160))
		}
	})
	return b.String(), cwd, title, err
}

func eachLine(path string, fn func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 256<<20)
	for sc.Scan() {
		fn(sc.Bytes())
	}
	return sc.Err()
}

// clip keeps the head and the (more informative) tail of long text.
func clip(s string, max int) string {
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s
	}
	head := max * 3 / 10
	tail := max - head - 20
	return string(r[:head]) + "\n…[clipped]…\n" + string(r[len(r)-tail:])
}

// ProcessedPath is where sleep remembers which transcripts it digested.
func ProcessedPath() string { return home.Path("state", "processed.json") }

// LoadProcessed reads the processed map (missing file = empty).
func LoadProcessed() (map[string]int64, error) {
	m := map[string]int64{}
	raw, err := os.ReadFile(ProcessedPath())
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(raw, &m)
}
