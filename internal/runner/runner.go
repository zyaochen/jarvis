// Package runner launches one headless worker (claude, codex or cursor-agent)
// through llm-relay presets and records what it did and what it cost.
package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/remote"
	"github.com/zyaochen/jarvis/internal/task"
)

// Efforts accepted by --effort.
var Efforts = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// Spec is one worker invocation.
type Spec struct {
	Preset         string
	Effort         string
	Model          string
	Role           string
	Prompt         string
	Cwd            string
	Schema         string     // JSON Schema text for structured output
	SchemaFile     string     // codex: path holding Schema (set by Run)
	Agents         string     // claude --agents JSON
	Resume         string     // claude --resume <session id>: continue a conversation
	PermissionMode string     // claude permission mode / codex sandbox hint
	ReadOnly       bool       // verifier: no edits
	Bare           bool       // claude --bare: skip hooks, CLAUDE.md, plugins
	Lean           bool       // claude: only the tools the role needs, no skills or MCP (see leanTools)
	NoPersist      bool       // do not write a session transcript
	NoTools        bool       // pure text task (sleep digests)
	Settings       string     // claude --settings JSON (gate hook)
	Env            []string   // extra KEY=VALUE for the worker and everything it starts
	Remote         *home.Host // when set, the worker runs on this host over ssh, in RemoteDir
	RemoteDir      string
	Timeout        time.Duration
	OutDir         string // where <name>.jsonl/.json/.md go
	Name           string // file stem, e.g. "3-builder"
}

// Result is what a worker returned.
type Result struct {
	Preset     string          `json:"preset"`
	Client     string          `json:"client"`
	Family     string          `json:"family"`
	Role       string          `json:"role"`
	Effort     string          `json:"effort,omitempty"`
	Model      string          `json:"model,omitempty"`
	Host       string          `json:"host,omitempty"`
	OK         bool            `json:"ok"`
	Error      string          `json:"error,omitempty"`
	Text       string          `json:"-"`
	Structured json.RawMessage `json:"structured,omitempty"`
	Session    string          `json:"session,omitempty"`
	TokensIn   int             `json:"tokens_in"`
	TokensOut  int             `json:"tokens_out"`
	CostUSD    float64         `json:"cost_usd"`
	Ms         int64           `json:"ms"`
	Argv       []string        `json:"argv"`
	// Partial: no result event arrived (timeout, kill); tokens are summed
	// from the messages seen and cost is unknown (0).
	Partial bool `json:"partial_usage,omitempty"`

	seen map[string]bool // claude message ids already counted
}

// Tokens is input plus output tokens.
func (r Result) Tokens() int { return r.TokensIn + r.TokensOut }

// Argv builds the command line for a spec. Pure, for tests. The prompt is
// not part of argv for claude/cursor (it goes to stdin); codex gets "-".
func Argv(cfg home.Config, s Spec) ([]string, error) {
	p, err := cfg.PresetFor(s.Preset)
	if err != nil {
		return nil, err
	}
	if !Efforts[s.Effort] {
		return nil, fmt.Errorf("effort must be low|medium|high|xhigh|max, got %q", s.Effort)
	}
	switch p.Client {
	case "claude":
		return claudeArgv(s), nil
	case "codex":
		return codexArgv(s), nil
	case "cursor":
		return cursorArgv(p, s), nil
	}
	return nil, fmt.Errorf("preset %s: unknown client %q", s.Preset, p.Client)
}

// leanTools is the built-in tool set a role needs. Tool schemas, the skill
// list and MCP servers are most of a default session's context (measured
// 2026-11-27 on cta: ~57k tokens per turn by default, ~14.5k lean), and a
// worker pays for them on every turn. CLAUDE.md, rules and memory stay, and
// the gate hook still runs (unlike --bare, which drops hooks).
func leanTools(s Spec) string {
	tools := []string{"Bash", "Read", "Edit", "Write", "Glob", "Grep"}
	if s.ReadOnly {
		tools = []string{"Bash", "Read", "Glob", "Grep"} // Bash is narrowed by --allowedTools
	}
	if s.Role == "researcher" {
		tools = append(tools, "WebFetch", "WebSearch")
	}
	if s.Agents != "" {
		tools = append(tools, "Agent")
	}
	return strings.Join(tools, ",")
}

// LeanFlags are the claude flags of a lean session for this spec's role.
func LeanFlags(s Spec) []string {
	return []string{"--tools", leanTools(s), "--disable-slash-commands", "--strict-mcp-config"}
}

func claudeArgv(s Spec) []string {
	a := []string{"llm-relay", "run", s.Preset, "-p", "--output-format", "stream-json", "--verbose"}
	add := func(flag, v string) {
		if v != "" {
			a = append(a, flag, v)
		}
	}
	add("--effort", s.Effort)
	add("--model", s.Model)
	add("--json-schema", s.Schema)
	add("--agents", s.Agents)
	add("--resume", s.Resume)
	add("--settings", s.Settings)
	switch {
	case s.ReadOnly:
		a = append(a, "--permission-mode", "dontAsk", "--allowedTools", "Read,Grep,Glob,Bash(ls:*),Bash(cat:*),Bash(git diff:*),Bash(git log:*),Bash(git status:*)")
	case s.PermissionMode != "":
		a = append(a, "--permission-mode", s.PermissionMode)
	}
	switch {
	case s.NoTools:
		a = append(a, "--tools", "")
	case s.Lean:
		a = append(a, LeanFlags(s)...)
	}
	if s.Bare {
		a = append(a, "--bare")
	}
	if s.NoPersist {
		a = append(a, "--no-session-persistence")
	}
	return a
}

func codexArgv(s Spec) []string {
	// Codex has no PreToolUse hook, so its sandbox is the only gate: never
	// grant full access, whatever the Claude-side permission mode is.
	sandbox := "workspace-write"
	if s.ReadOnly || s.NoTools {
		sandbox = "read-only"
	}
	a := []string{"llm-relay", "run", s.Preset, "exec", "--json", "--skip-git-repo-check", "-s", sandbox}
	if s.Effort != "" {
		effort := s.Effort
		if effort == "max" {
			effort = "xhigh"
		}
		a = append(a, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
	}
	if s.Model != "" {
		a = append(a, "-m", s.Model)
	}
	if s.SchemaFile != "" {
		a = append(a, "--output-schema", s.SchemaFile)
	}
	if s.NoPersist {
		a = append(a, "--ephemeral")
	}
	return append(a, "-")
}

func cursorArgv(p home.Preset, s Spec) []string {
	model := s.Model
	if model == "" {
		model = p.Model
	}
	if s.Effort != "" && model != "" && !strings.Contains(model, "[") {
		model += "[effort=" + s.Effort + "]"
	}
	a := []string{"cursor-agent", "-p", "--output-format", "stream-json"}
	if model != "" {
		a = append(a, "--model", model)
	}
	if s.ReadOnly || s.NoTools {
		a = append(a, "--mode", "ask")
	} else if s.PermissionMode == "bypassPermissions" {
		a = append(a, "--force")
	}
	return a
}

// Run executes the worker, streams raw events to OutDir/Name.jsonl and
// writes OutDir/Name.json (summary) and OutDir/Name.md (final text).
func Run(ctx context.Context, cfg home.Config, s Spec) (Result, error) {
	if s.OutDir == "" {
		return Result{}, errors.New("runner: OutDir is required")
	}
	if err := os.MkdirAll(s.OutDir, 0o755); err != nil {
		return Result{}, err
	}
	if p, err := cfg.PresetFor(s.Preset); err == nil && p.Client == "codex" && s.Schema != "" {
		if s.Remote != nil {
			return Result{}, errors.New("runner: codex structured output needs a local schema file; run it locally")
		}
		s.SchemaFile = filepath.Join(s.OutDir, s.Name+".schema.json")
		if err := home.WriteFile(s.SchemaFile, []byte(s.Schema)); err != nil {
			return Result{}, err
		}
	}
	argv, err := Argv(cfg, s)
	if err != nil {
		return Result{}, err
	}
	p, _ := cfg.PresetFor(s.Preset) // validated by Argv
	res := Result{Preset: s.Preset, Client: p.Client, Family: p.Family, Role: s.Role, Effort: s.Effort, Model: s.Model, Argv: redactArgv(argv)}
	if s.Remote != nil {
		res.Host = s.Remote.SSH
	}
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	start := time.Now()
	runErr := execute(ctx, argv, s, &res)
	res.Ms = time.Since(start).Milliseconds()
	if runErr != nil && res.Error == "" {
		res.Error = runErr.Error()
	}
	res.OK = runErr == nil && res.Error == ""
	return res, writeRecords(s, res)
}

func execute(ctx context.Context, argv []string, s Spec, res *Result) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = s.Cwd
	env := append([]string{"JARVIS_ROLE=" + s.Role}, s.Env...)
	cmd.Env = append(os.Environ(), env...)
	if s.Remote != nil {
		wrapped := remote.Command(*s.Remote, s.RemoteDir, env, argv)
		cmd = exec.CommandContext(ctx, wrapped[0], wrapped[1:]...)
	}
	cmd.Stdin = strings.NewReader(s.Prompt)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	raw, err := os.Create(filepath.Join(s.OutDir, s.Name+".jsonl"))
	if err != nil {
		return err
	}
	defer raw.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", argv[0], err)
	}
	parse := parserFor(res.Client)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if _, err := raw.Write(append(line, '\n')); err != nil {
			return err
		}
		parse(line, res)
	}
	scanErr := sc.Err()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("worker timed out or was cancelled: %w", ctx.Err())
	}
	if waitErr != nil {
		return fmt.Errorf("%s exited: %w; stderr: %s", argv[0], waitErr, tail(stderr.String(), 600))
	}
	return scanErr
}

func writeRecords(s Spec, res Result) error {
	if err := home.WriteJSON(filepath.Join(s.OutDir, s.Name+".json"), res); err != nil {
		return err
	}
	return home.WriteFile(filepath.Join(s.OutDir, s.Name+".md"), []byte(res.Text))
}

// redactArgv drops prompt-sized arguments (schemas, agents) from the record.
func redactArgv(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if len(a) > 200 {
			a = a[:80] + "…(" + fmt.Sprint(len(a)) + " bytes)"
		}
		out[i] = a
	}
	return out
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// Record converts a result into the task ledger entry.
func Record(n int, r Result) task.Run {
	return task.Run{
		N: n, At: home.Stamp(), Role: r.Role, Preset: r.Preset, Client: r.Client, Family: r.Family,
		Effort: r.Effort, Model: r.Model, Host: r.Host, OK: r.OK, Error: r.Error,
		TokensIn: r.TokensIn, TokensOut: r.TokensOut, CostUSD: r.CostUSD, Ms: r.Ms, Session: r.Session,
	}
}
