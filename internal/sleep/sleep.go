// Package sleep is the nightly consolidation: debrief each of the day's
// sessions with a cheap model, consolidate the episodes with a strong one,
// apply journaled fact changes, file proposals, and leave a summary.
package sleep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zyaochen/jarvis/internal/fm"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/sessions"
)

// Opts control one sleep.
type Opts struct {
	Day          time.Time
	DryRun       bool
	MaxSessions  int
	SkillsDoctor bool
}

// Report is the record of one night, also the input of the brief.
type Report struct {
	Date         string         `json:"date"`
	Candidates   int            `json:"candidates"`
	Selected     int            `json:"selected"`
	Episodes     []string       `json:"episodes"`
	Outcomes     map[string]int `json:"outcomes"`
	Failures     []string       `json:"failures,omitempty"`
	BudgetHit    bool           `json:"budget_hit,omitempty"`
	Facts        []memory.Entry `json:"facts,omitempty"`
	FactErrors   []string       `json:"fact_errors,omitempty"`
	Proposals    []string       `json:"proposals,omitempty"`
	TaskNotes    int            `json:"task_notes"`
	Inbox        int            `json:"inbox"`
	SkillsDoctor []string       `json:"skills_doctor,omitempty"`
	Playbooks    []string       `json:"playbooks,omitempty"` // "new x" / "update y"
	Expired      []string       `json:"expired,omitempty"`   // proposals that timed out
	Tokens       int            `json:"tokens"`
	CostUSD      float64        `json:"cost_usd"`
	Summary      string         `json:"summary"`
	EstTokens    int            `json:"est_tokens,omitempty"`
	Plan         []string       `json:"plan,omitempty"` // selected sessions, one line each

	doctorText []string // skills doctor reports, handed to consolidate
}

// Dir is where one night's files live.
func Dir(date string) string { return home.Path("episodes", date) }

func workDir(date string) string { return home.Path("state", "sleep", date) }

// Run performs (or, with DryRun, plans) one night of consolidation.
func Run(ctx context.Context, cfg home.Config, o Opts) (*Report, error) {
	date := o.Day.Format("2006-01-02")
	rep := &Report{Date: date, Outcomes: map[string]int{}}
	sel, err := selectSessions(cfg, o, rep)
	if err != nil {
		return nil, err
	}
	if o.DryRun {
		return rep, nil
	}
	eps, err := mergeEpisodes(date, debriefAll(ctx, cfg, date, sel, rep))
	if err != nil {
		return rep, err
	}
	// Count every episode of the day, including ones debriefed by an earlier run.
	rep.Episodes = rep.Episodes[:0]
	for _, e := range eps {
		rep.Episodes = append(rep.Episodes, e.ID)
	}
	inbox, err := readInbox()
	if err != nil {
		return rep, err
	}
	rep.Inbox = len(inbox)
	if o.SkillsDoctor {
		rep.SkillsDoctor, rep.doctorText = skillsDoctor(ctx, date)
	}
	growPlaybooks(ctx, cfg, date, rep)
	if rep.Expired, err = proposal.Expire(cfg.Sleep.ProposalTTLDays, o.Day); err != nil {
		rep.Failures = append(rep.Failures, "expire proposals: "+err.Error())
	}
	if len(eps) == 0 && len(inbox) == 0 {
		rep.Summary = "今天没有可整理的会话。"
		return rep, finish(rep)
	}
	out, err := consolidate(ctx, cfg, date, eps, inbox, rep)
	if err != nil {
		rep.Failures = append(rep.Failures, "consolidate: "+err.Error()+" (rerun `jarvis sleep --date "+date+"` to retry; episodes are kept)")
		return rep, finish(rep)
	}
	applyOutput(cfg, date, out, rep)
	if err := archiveInbox(date); err != nil {
		rep.Failures = append(rep.Failures, "inbox: "+err.Error())
	}
	return rep, finish(rep)
}

// mergeEpisodes keeps every episode debriefed for date across reruns, so a
// failed consolidation can be retried without re-reading transcripts.
func mergeEpisodes(date string, fresh []Episode) ([]Episode, error) {
	path := filepath.Join(workDir(date), "episodes.json")
	var all []Episode
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &all); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	seen := map[string]int{}
	for i, e := range all {
		seen[e.ID] = i
	}
	for _, e := range fresh {
		if i, ok := seen[e.ID]; ok {
			all[i] = e
			continue
		}
		seen[e.ID] = len(all)
		all = append(all, e)
	}
	return all, home.WriteJSON(path, all)
}

func selectSessions(cfg home.Config, o Opts, rep *Report) ([]sessions.Session, error) {
	processed, err := sessions.LoadProcessed()
	if err != nil {
		return nil, err
	}
	all, err := sessions.Collect(sessions.Filter{
		Day: o.Day, MinBytes: cfg.Sleep.MinBytes, SkipPrefixes: cfg.Sleep.SkipProjectPrefix,
		Processed: processed, MaxChars: cfg.Sleep.SessionChars,
		ClaudeRoot: home.Expand("~/.claude/projects"), CodexRoot: home.Expand("~/.codex/sessions"),
	})
	if err != nil {
		return nil, err
	}
	rep.Candidates = len(all)
	max := cfg.Sleep.MaxSessions
	if o.MaxSessions > 0 {
		max = o.MaxSessions
	}
	if len(all) > max {
		rep.Failures = append(rep.Failures, fmt.Sprintf("%d sessions over max_sessions=%d were left for another night", len(all)-max, max))
		all = all[:max]
	}
	rep.Selected = len(all)
	for _, s := range all {
		// ~3.5 chars per token for mixed Chinese/English, plus prompt and output.
		rep.EstTokens += len([]rune(s.Text))*10/35 + 1500
		rep.Plan = append(rep.Plan, fmt.Sprintf("%-6s %6dKB %s  %.60s", s.Client, s.Size/1024, s.Cwd, s.Title))
	}
	return all, nil
}

func episodeID(date, path string) string {
	sum := sha256.Sum256([]byte(path))
	return date + "-" + hex.EncodeToString(sum[:4])
}

func debriefAll(ctx context.Context, cfg home.Config, date string, sel []sessions.Session, rep *Report) []Episode {
	var mu sync.Mutex
	var eps []Episode
	sem := make(chan struct{}, max(1, cfg.Sleep.Concurrency))
	var wg sync.WaitGroup
	for _, s := range sel {
		mu.Lock()
		over := rep.Tokens >= cfg.Sleep.DailyTokenBudget
		if over {
			rep.BudgetHit = true
		}
		mu.Unlock()
		if over {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(s sessions.Session) {
			defer wg.Done()
			defer func() { <-sem }()
			ep, res, err := debriefOne(ctx, cfg, date, s)
			mu.Lock()
			defer mu.Unlock()
			rep.Tokens += res.Tokens()
			rep.CostUSD += res.CostUSD
			if err != nil {
				rep.Failures = append(rep.Failures, fmt.Sprintf("debrief %s: %v", filepath.Base(s.Path), err))
				return
			}
			eps = append(eps, ep)
			rep.Outcomes[ep.Outcome]++
			markProcessed(s)
		}(s)
	}
	wg.Wait()
	for _, ep := range eps {
		rep.Episodes = append(rep.Episodes, ep.ID)
	}
	return eps
}

func debriefOne(ctx context.Context, cfg home.Config, date string, s sessions.Session) (Episode, runner.Result, error) {
	id := episodeID(date, s.Path)
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: cfg.Sleep.DebriefPreset, Effort: "low", Role: "debrief", Prompt: debriefPrompt(s),
		Cwd: scratch(), Schema: episodeSchema, Bare: true, NoPersist: true, NoTools: true,
		Timeout: 10 * time.Minute, OutDir: filepath.Join(workDir(date), "debrief"), Name: id,
	})
	if err != nil {
		return Episode{}, res, err
	}
	if !res.OK {
		return Episode{}, res, errors.New(res.Error)
	}
	ep := Episode{ID: id, Client: s.Client, Cwd: s.Cwd}
	if err := decode(res, &ep); err != nil {
		return Episode{}, res, err
	}
	ep.ID, ep.Client, ep.Cwd = id, s.Client, s.Cwd
	return ep, res, writeEpisode(date, s, ep)
}

func decode(res runner.Result, v any) error {
	body := res.Structured
	if len(body) == 0 {
		text := strings.TrimSpace(res.Text)
		text = strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(text, "```json"), "```"), "```")
		body = json.RawMessage(strings.TrimSpace(text))
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("model output is not the expected JSON: %w (%.200s)", err, res.Text)
	}
	return nil
}

func scratch() string {
	d := home.Path("state", "scratch")
	_ = os.MkdirAll(d, 0o755) // runner reports a clear error if the dir is unusable
	return d
}

var processedMu sync.Mutex

func markProcessed(s sessions.Session) {
	processedMu.Lock()
	defer processedMu.Unlock()
	m, err := sessions.LoadProcessed()
	if err != nil {
		m = map[string]int64{}
	}
	m[s.Path] = s.Size
	if err := home.WriteJSON(sessions.ProcessedPath(), m); err != nil {
		fmt.Fprintln(os.Stderr, "sleep: processed.json:", err)
	}
}

func writeEpisode(date string, s sessions.Session, ep Episode) error {
	d := fm.New()
	d.Set("id", ep.ID)
	d.Set("date", date)
	d.Set("client", s.Client)
	d.Set("project", s.Project)
	d.Set("cwd", s.Cwd)
	d.Set("title", redact.String(ep.Title))
	d.Set("outcome", ep.Outcome)
	d.Set("source", s.Path)
	var b strings.Builder
	fmt.Fprintf(&b, "\n## 目标\n\n%s\n\n## 经过与结果\n\n%s\n", ep.Goal, ep.Summary)
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n\n- %s\n", title, strings.Join(items, "\n- "))
	}
	list("用户纠正", ep.UserCorrections)
	list("偏好", ep.Preferences)
	list("踩坑", ep.Pitfalls)
	list("未完成", ep.OpenItems)
	list("产物", ep.Artifacts)
	if ep.ReusableWorkflow != "" {
		fmt.Fprintf(&b, "\n## 可复用流程\n\n%s\n", ep.ReusableWorkflow)
	}
	d.Body = redact.String(b.String())
	return home.WriteFile(filepath.Join(Dir(date), ep.ID+".md"), []byte(d.String()))
}
