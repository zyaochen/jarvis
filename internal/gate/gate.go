// Package gate is the PreToolUse hook that enforces G3 (irreversible) and
// self-modification limits for the director and every Claude worker.
//
// A G3 command runs only after the human grants a one-time approval with
// `jarvis approve -- '<exact command>'`; the agent itself may never approve.
package gate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

// Input is the subset of the Claude Code PreToolUse payload we use.
type Input struct {
	SessionID string         `json:"session_id"`
	Cwd       string         `json:"cwd"`
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

// Decision is the gate verdict.
type Decision struct {
	Deny   bool
	Level  string // G2 | G3 | self
	Reason string
}

type pattern struct {
	re    *regexp.Regexp
	level string
	why   string
}

var bashRules = []pattern{
	{regexp.MustCompile(`\bjarvis\s+(approve|proposal\s+apply|fact\s+revert|task\s+land|eval\s+approve)\b`), "self", "only the human may approve, apply proposals, revert facts, land a worktree or approve an eval case"},
	{regexp.MustCompile(`(>|\bsed\s+-i|\btee\b|\bmv\b|\bcp\b|\brm\b|\btruncate\b)[^;|&]*\b(TASK\.md|STATUS\.json|approvals\.json|jarvis\.json|evals/(cases|fixtures|captured)/)`), "self", "task contracts, verdicts, eval cases and gate state change only through jarvis commands"},
	{regexp.MustCompile(`\bgit\s+(push|merge|rebase)\b`), "G3", "publishes or rewrites history"},
	{regexp.MustCompile(`\bgit\s+(reset\s+--hard|clean\s+-[a-z]*f|branch\s+-D|checkout\s+--\s|restore\s+--source)`), "G3", "discards work"},
	{regexp.MustCompile(`\brm\s+(-[a-zA-Z]*[rR][a-zA-Z]*|--recursive)\b`), "G3", "recursive delete"},
	{regexp.MustCompile(`\b(kubectl|kubecli)\s+(delete|apply|replace|patch|scale|drain|cordon|rollout)\b`), "G3", "changes a cluster"},
	{regexp.MustCompile(`\bhelm\s+(install|upgrade|uninstall|rollback)\b`), "G3", "changes a cluster"},
	{regexp.MustCompile(`\blark-cli\b[^|;&]*\s--yes\b`), "G3", "confirmed write to Feishu / Lark"},
	{regexp.MustCompile(`\blaunchctl\s+(bootout|unload|kickstart\s+-k|remove)\b`), "G3", "stops a running service"},
	{regexp.MustCompile(`\bllm-relay\s+(restart|install-agent|stop)\b`), "G3", "restarts the shared model gateway"},
	{regexp.MustCompile(`(?i)\b(drop\s+(table|database)|truncate\s+table|delete\s+from)\b`), "G3", "destructive SQL"},
	{regexp.MustCompile(`(^|[;&|]\s*)sudo\b`), "G3", "root"},
	{regexp.MustCompile(`\b(npm|pnpm|yarn)\s+publish\b|\bgh\s+(pr\s+merge|release\s+create|repo\s+delete)\b`), "G3", "publishes"},
}

// Live skills are symlinked into every session, so Jarvis agents change them
// only in a task worktree (`jarvis task worktree`), and the human lands it.
const (
	gitWrite     = `(add|commit|checkout|switch|stash|reset|restore|cherry-pick|am|apply|merge|rebase|pull|mv|rm)\b`
	liveSkillWhy = "live skills change only in a task worktree (`jarvis task worktree <id> --repo <skill dir>`), which the human lands with `jarvis task land`"
)

var cwdWriteRe = regexp.MustCompile(`\bgit\s+` + gitWrite + `|\bsed\s+-i|\btee\b|\bmv\b|\bcp\b|\brm\b`)

// config is jarvis.json, or the defaults when there is none yet: the gate
// must keep working before `jarvis init` and when the file is broken.
func config() home.Config {
	cfg, _ := home.Load() // Load returns the defaults alongside any error
	return cfg
}

// liveSkillRoots are checked both as written and after resolving symlinks.
func liveSkillRoots(cfg home.Config) []string {
	out := make([]string, 0, len(cfg.Gate.SkillRoots))
	for _, r := range cfg.Gate.SkillRoots {
		out = append(out, filepath.Clean(home.Expand(r)))
	}
	return out
}

// rules are the built-in rules plus the ones jarvis.json adds: writes into
// the live skill roots and any extra G3 patterns.
func rules(cfg home.Config) ([]pattern, error) {
	out := append([]pattern(nil), bashRules...)
	if alts := skillPathAlts(cfg); alts != "" {
		skillPath := `(` + alts + `)(/|\b)`
		out = append(out,
			pattern{regexp.MustCompile(`(>|\bsed\s+-i|\btee\b|\bmv\b|\bcp\b|\brm\b|\bln\b|\btouch\b|\bmkdir\b)[^;|&]*` + skillPath), "self", liveSkillWhy},
			pattern{regexp.MustCompile(`\bgit\s+-C\s+\S*` + skillPath + `\S*\s+` + gitWrite), "self", liveSkillWhy})
	}
	for _, expr := range cfg.Gate.ExtraG3 {
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("jarvis.json gate.extra_g3 %q: %w", expr, err)
		}
		out = append(out, pattern{re, "G3", "matches gate.extra_g3 in jarvis.json"})
	}
	return out, nil
}

// skillPathAlts matches a skill root however a command spells it (~/x,
// $HOME/x, /abs/x): the part below the home directory, or the absolute path.
func skillPathAlts(cfg home.Config) string {
	h, _ := os.UserHomeDir()
	var alts []string
	for _, root := range liveSkillRoots(cfg) {
		if rel, err := filepath.Rel(h, root); h != "" && err == nil && !strings.HasPrefix(rel, "..") {
			root = rel
		}
		alts = append(alts, regexp.QuoteMeta(filepath.ToSlash(root)))
	}
	return strings.Join(alts, "|")
}

// liveSkill reports whether path is in a live skill checkout.
func liveSkill(cfg home.Config, path string) bool {
	if path == "" {
		return false
	}
	p := filepath.Clean(home.Expand(path))
	candidates := []string{p}
	// Resolve the deepest existing ancestor: the file itself may be new.
	for dir := p; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			rest, _ := filepath.Rel(dir, p)
			candidates = append(candidates, filepath.Join(real, rest))
			break
		}
	}
	for _, c := range candidates {
		for _, wt := range task.ActiveWorktrees() {
			if under(c, wt) {
				return false
			}
		}
	}
	for _, c := range candidates {
		for _, root := range liveSkillRoots(cfg) {
			if real, err := filepath.EvalSymlinks(root); err == nil && under(c, real) || under(c, root) {
				return true
			}
		}
	}
	return false
}

func under(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+string(os.PathSeparator))
}

// Evaluate decides on one tool call. approvals may consume a matching token.
func Evaluate(in Input, approvals *Store) (Decision, error) {
	cfg := config()
	switch in.ToolName {
	case "Bash":
		cmd, _ := in.ToolInput["command"].(string)
		if liveSkill(cfg, in.Cwd) && cwdWriteRe.MatchString(cmd) {
			return Decision{Deny: true, Level: "self", Reason: "blocked: " + liveSkillWhy + "."}, nil
		}
		return evalBash(cfg, cmd, approvals)
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
		path, _ := in.ToolInput["file_path"].(string)
		if path == "" {
			path, _ = in.ToolInput["notebook_path"].(string)
		}
		if protected(path) {
			return Decision{Deny: true, Level: "self", Reason: path + " is protected: gates, approvals and global rules change only by the human"}, nil
		}
		if liveSkill(cfg, path) {
			return Decision{Deny: true, Level: "self", Reason: "blocked: " + liveSkillWhy + "."}, nil
		}
	}
	return Decision{}, nil
}

// scrubWorktrees blanks out active task worktree paths, which sit beside
// the live skill repos and would otherwise match the live-skill rules.
func scrubWorktrees(cmd string) string {
	h, _ := os.UserHomeDir()
	for _, wt := range task.ActiveWorktrees() {
		cmd = strings.ReplaceAll(cmd, wt, "<worktree>")
		if rel, err := filepath.Rel(h, wt); err == nil && !strings.HasPrefix(rel, "..") {
			cmd = strings.ReplaceAll(cmd, "~/"+rel, "<worktree>")
			cmd = strings.ReplaceAll(cmd, "$HOME/"+rel, "<worktree>")
		}
	}
	return cmd
}

func evalBash(cfg home.Config, cmd string, approvals *Store) (Decision, error) {
	all, err := rules(cfg)
	if err != nil {
		return Decision{}, err
	}
	scrubbed := ""
	for _, r := range all {
		target := cmd
		if r.why == liveSkillWhy {
			if scrubbed == "" {
				scrubbed = scrubWorktrees(cmd)
			}
			target = scrubbed
		}
		if !r.re.MatchString(target) {
			continue
		}
		if r.level == "G3" && approvals != nil {
			ok, err := approvals.Consume(cmd)
			if err != nil {
				return Decision{}, err
			}
			if ok {
				return Decision{}, nil
			}
		}
		return Decision{Deny: true, Level: r.level, Reason: reason(r, cmd)}, nil
	}
	return Decision{}, nil
}

func reason(r pattern, cmd string) string {
	if r.level == "self" {
		return "blocked: " + r.why + "."
	}
	return fmt.Sprintf("G3 (%s) needs the human. Do not rephrase the command to slip past this gate. "+
		"Mark the task: `jarvis task set <id> --state awaiting_human --note \"<why this command is needed>\"`, "+
		"and ask the human to run: jarvis approve -- %s", r.why, shellQuote(cmd))
}

func protected(path string) bool {
	if path == "" {
		return false
	}
	p := filepath.Clean(home.Expand(path))
	// The contract and the verdicts are written by jarvis commands only;
	// editing them by hand would let an agent grade its own work.
	if rel, err := filepath.Rel(home.Path("tasks"), p); err == nil && !strings.HasPrefix(rel, "..") {
		if base := filepath.Base(rel); strings.Count(rel, string(os.PathSeparator)) == 1 && (base == "TASK.md" || base == "STATUS.json") {
			return true
		}
	}
	for _, prefix := range []string{
		home.Path(".claude"),
		home.Path("state", "approvals.json"),
		home.Path("journal"),
		home.Path("jarvis.json"),
		home.Path("evals", "cases"), // the judge of every future change
		home.Path("evals", "fixtures"),
		home.Path("evals", "captured"),
		home.Expand("~/.claude/settings.json"),
		home.Expand("~/.claude/CLAUDE.md"),
		home.Expand("~/.claude/rules"),
		home.Expand("~/Library/LaunchAgents"),
	} {
		if p == prefix || strings.HasPrefix(p, prefix+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Hook reads a PreToolUse payload from r and writes the hook response to w.
// Unparseable input fails closed (exit code 2 blocks the tool call).
func Hook(r io.Reader, w io.Writer) (exitCode int) {
	var in Input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		fmt.Fprintf(os.Stderr, "jarvis gate: unreadable hook input: %v\n", err)
		return 2
	}
	d, err := Evaluate(in, &Store{Path: home.Path("state", "approvals.json")})
	if err != nil {
		fmt.Fprintf(os.Stderr, "jarvis gate: %v\n", err)
		return 2
	}
	logDecision(in, d)
	if !d.Deny {
		return 0
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": d.Reason,
	}}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		return 2
	}
	return 0
}

func logDecision(in Input, d Decision) {
	if !d.Deny {
		return
	}
	rec := map[string]any{"at": home.Stamp(), "session": in.SessionID, "tool": in.ToolName, "level": d.Level, "role": os.Getenv("JARVIS_ROLE")}
	if cmd, ok := in.ToolInput["command"].(string); ok {
		rec["command"] = cmd
	}
	raw, _ := json.Marshal(rec) // map of strings and bools always marshals
	path := home.Path("state", "gate.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "jarvis gate: log: %v\n", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jarvis gate: log: %v\n", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "jarvis gate: log: %v\n", err)
	}
}

// Approval is a one-time grant for one exact command.
type Approval struct {
	Hash    string `json:"hash"`
	Command string `json:"command"`
	Task    string `json:"task,omitempty"`
	Expires string `json:"expires"`
	Granted string `json:"granted"`
}

// Store persists approvals in state/approvals.json.
type Store struct{ Path string }

func hash(cmd string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(cmd)))
	return hex.EncodeToString(sum[:])
}

// Grant adds a one-time approval valid for ttl.
func (s *Store) Grant(cmd, taskID string, ttl time.Duration) error {
	return s.locked(func(list []Approval) ([]Approval, error) {
		now := home.Now()
		return append(prune(list, now), Approval{
			Hash: hash(cmd), Command: cmd, Task: taskID,
			Granted: now.Format(time.RFC3339), Expires: now.Add(ttl).Format(time.RFC3339),
		}), nil
	})
}

// Consume reports whether cmd had a live approval, removing it if so.
func (s *Store) Consume(cmd string) (bool, error) {
	found := false
	err := s.locked(func(list []Approval) ([]Approval, error) {
		live := prune(list, home.Now())
		h := hash(cmd)
		for i, a := range live {
			if a.Hash == h {
				found = true
				return append(live[:i], live[i+1:]...), nil
			}
		}
		return live, nil
	})
	return found, err
}

func prune(list []Approval, now time.Time) []Approval {
	out := list[:0]
	for _, a := range list {
		if exp, err := time.Parse(time.RFC3339, a.Expires); err == nil && now.Before(exp) {
			out = append(out, a)
		}
	}
	return out
}

func (s *Store) locked(fn func([]Approval) ([]Approval, error)) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var list []Approval
	raw, err := os.ReadFile(s.Path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(raw, &list); err != nil {
			return fmt.Errorf("%s: %w", s.Path, err)
		}
	}
	list, err = fn(list)
	if err != nil {
		return err
	}
	return home.WriteJSON(s.Path, list)
}
