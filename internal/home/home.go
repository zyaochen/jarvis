// Package home resolves the Jarvis home directory and its configuration.
package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Preset describes one llm-relay preset (or a direct client) for routing.
type Preset struct {
	Client string `json:"client"`          // claude | codex | cursor
	Family string `json:"family"`          // model family; verifier must differ from builder
	Tier   string `json:"tier"`            // cheap | strong
	Model  string `json:"model,omitempty"` // cursor only: model passed to cursor-agent
}

// SleepConfig tunes the nightly consolidation.
type SleepConfig struct {
	DebriefPreset     string   `json:"debrief_preset"`
	ConsolidatePreset string   `json:"consolidate_preset"`
	DailyTokenBudget  int      `json:"daily_token_budget"`
	MaxSessions       int      `json:"max_sessions"`
	MinBytes          int64    `json:"min_bytes"`
	SessionChars      int      `json:"session_chars"`
	MaxFactOps        int      `json:"max_fact_ops"`
	Concurrency       int      `json:"concurrency"`
	SkillsDoctorDay   string   `json:"skills_doctor_weekday"`
	SkipProjectPrefix []string `json:"skip_project_prefixes"`
	PlaybookMinWins   int      `json:"playbook_min_wins"` // green tasks before a playbook is proposed as a skill
	ProposalTTLDays   int      `json:"proposal_ttl_days"` // pending proposals older than this expire
}

// BriefConfig is where the morning brief goes.
type BriefConfig struct {
	UserID string `json:"user_id"`
	As     string `json:"as"`
}

// GateConfig extends the built-in gate rules for this machine.
type GateConfig struct {
	// SkillRoots are live skill directories (often symlinked into every
	// session); Jarvis agents may change them only in a task worktree.
	SkillRoots []string `json:"skill_roots"`
	// ExtraG3 are additional regexps for irreversible shell commands, e.g.
	// a local platform CLI's confirmed writes or a private registry publish.
	ExtraG3 []string `json:"extra_g3"`
}

// Host is a machine workers can run on over SSH (`jarvis run --host`).
type Host struct {
	SSH  string `json:"ssh"`  // ssh destination, e.g. an alias from ~/.ssh/config
	Root string `json:"root"` // remote directory holding <task>/work copies
}

// TickConfig tunes `jarvis tick`: schedules and the heartbeat.
type TickConfig struct {
	IntervalMin    int     `json:"interval_min"`     // launchd StartInterval
	ActiveHours    string  `json:"active_hours"`     // "08:00-23:00"; notices wait outside it; "" = always
	StaleHours     int     `json:"stale_hours"`      // an open task untouched this long is reported once
	Preset         string  `json:"preset"`           // director preset for scheduled tasks
	MaxParallel    int     `json:"max_parallel"`     // headless directors running at once
	DailyBudgetUSD float64 `json:"daily_budget_usd"` // scheduled work stops dispatching past this
	LaunchdLabel   string  `json:"launchd_label"`
}

// Config is $JARVIS_HOME/jarvis.json.
type Config struct {
	Presets              map[string]Preset `json:"presets"`
	MemoryDir            string            `json:"memory_dir"`
	WorkerPermissionMode string            `json:"worker_permission_mode"`
	VerifyTimeoutSec     int               `json:"verify_timeout_sec"`
	RunTimeoutMin        int               `json:"run_timeout_min"`
	Sleep                SleepConfig       `json:"sleep"`
	Brief                BriefConfig       `json:"brief"`
	Gate                 GateConfig        `json:"gate"`
	Tick                 TickConfig        `json:"tick"`
	Hosts                map[string]Host   `json:"hosts,omitempty"`
	LaunchdLabel         string            `json:"launchd_label"`
}

// Dir is the Jarvis home: $JARVIS_HOME or ~/jarvis.
func Dir() string {
	if d := os.Getenv("JARVIS_HOME"); d != "" {
		return d
	}
	return Expand("~/jarvis")
}

// Path joins elements under the Jarvis home.
func Path(elem ...string) string {
	return filepath.Join(append([]string{Dir()}, elem...)...)
}

// Expand resolves a leading ~/.
func Expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// defaultMemoryDir is Claude Code's auto-memory for sessions started in the
// home directory: projects/<home path with "/" as "-">/memory.
func defaultMemoryDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "~/.claude/memory"
	}
	return filepath.Join("~", ".claude", "projects", strings.ReplaceAll(h, string(os.PathSeparator), "-"), "memory")
}

// Default is the configuration written by `jarvis init`.
func Default() Config {
	return Config{
		Presets: map[string]Preset{
			"ccl": {Client: "claude", Family: "kimi", Tier: "cheap"},
			"ccm": {Client: "claude", Family: "claude", Tier: "strong"},
			"cta": {Client: "claude", Family: "claude", Tier: "strong"},
			"cxr": {Client: "codex", Family: "gpt", Tier: "strong"},
		},
		MemoryDir:            defaultMemoryDir(),
		WorkerPermissionMode: "bypassPermissions",
		VerifyTimeoutSec:     900,
		RunTimeoutMin:        120,
		Sleep: SleepConfig{
			DebriefPreset:     "ccl",
			ConsolidatePreset: "cta",
			DailyTokenBudget:  3_000_000,
			MaxSessions:       80,
			MinBytes:          20 * 1024,
			SessionChars:      24_000,
			MaxFactOps:        8,
			Concurrency:       4,
			SkillsDoctorDay:   "Monday",
			SkipProjectPrefix: []string{"-private-tmp", "-tmp"},
			PlaybookMinWins:   3,
			ProposalTTLDays:   14,
		},
		Gate:         GateConfig{SkillRoots: []string{"~/.claude/skills", "~/.codex/skills"}},
		LaunchdLabel: "local.jarvis.sleep",
		Tick: TickConfig{IntervalMin: 15, ActiveHours: "08:00-23:00", StaleHours: 24, Preset: "cta",
			MaxParallel: 2, DailyBudgetUSD: 10, LaunchdLabel: "local.jarvis.tick"},
		Brief: BriefConfig{As: "bot"},
	}
}

// Load reads jarvis.json; missing fields fall back to Default.
func Load() (Config, error) {
	cfg := Default()
	raw, err := os.ReadFile(Path("jarvis.json"))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("%s missing: run `jarvis init`", Path("jarvis.json"))
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("parse jarvis.json: %w", err)
	}
	cfg.MemoryDir = Expand(cfg.MemoryDir)
	return cfg, nil
}

// PresetFor returns a configured preset or a clear error.
func (c Config) PresetFor(name string) (Preset, error) {
	p, ok := c.Presets[name]
	if !ok {
		return p, fmt.Errorf("unknown preset %q (configure it in jarvis.json)", name)
	}
	return p, nil
}

// WriteJSON writes v as indented JSON via a temp file and rename.
func WriteJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(raw, '\n'))
}

// WriteFile writes atomically, creating parent directories.
func WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Now is overridable in tests.
var Now = time.Now

// Stamp is the RFC3339 time used in all records.
func Stamp() string { return Now().Format(time.RFC3339) }
