package sleep

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/recall"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

func consolidate(ctx context.Context, cfg home.Config, date string, eps []Episode, inbox []string, rep *Report) (ConsolidateOutput, error) {
	in, err := gatherContext(cfg, date, eps, inbox)
	if err != nil {
		return ConsolidateOutput{}, err
	}
	in.Doctor = rep.doctorText
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: cfg.Sleep.ConsolidatePreset, Effort: "high", Role: "consolidate", Prompt: consolidatePrompt(in),
		Cwd: scratch(), Schema: consolidateSchema, Bare: true, NoPersist: true, NoTools: true,
		Timeout: 30 * time.Minute, OutDir: workDir(date), Name: "consolidate",
	})
	rep.Tokens += res.Tokens()
	rep.CostUSD += res.CostUSD
	if err != nil {
		return ConsolidateOutput{}, err
	}
	if !res.OK {
		return ConsolidateOutput{}, errors.New(res.Error)
	}
	var out ConsolidateOutput
	return out, decode(res, &out)
}

func gatherContext(cfg home.Config, date string, eps []Episode, inbox []string) (consolidateInput, error) {
	in := consolidateInput{Date: date, Episodes: eps, Inbox: inbox}
	if raw, err := os.ReadFile(home.Path("PROFILE.md")); err == nil {
		in.Profile = string(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return in, err
	}
	usage, since, err := recall.Usage()
	if err != nil {
		return in, err
	}
	in.RecallSince = since
	facts, err := memory.Catalog(cfg.MemoryDir, func(file string) string {
		if u := usage[filepath.Join(cfg.MemoryDir, file)]; u.Count > 0 {
			return fmt.Sprintf("（召回 %d 次，最近 %.10s）", u.Count, u.Last)
		}
		return ""
	})
	if err != nil {
		return in, err
	}
	in.Facts = facts
	tasks, err := task.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sleep: task list:", err)
	}
	for _, t := range tasks {
		if t.Pending() {
			in.OpenTasks = append(in.OpenTasks, fmt.Sprintf("- %s [%s] %s", t.ID, t.Status.State, t.Title()))
		}
	}
	for _, status := range []string{"rejected", "expired"} {
		ps, err := proposal.List(status)
		if err != nil {
			return in, err
		}
		for _, p := range ps {
			in.Rejected = append(in.Rejected, fmt.Sprintf("- [%s] %s: %s", status, p.Title, clip(strings.TrimSpace(p.Body), 600)))
		}
	}
	return in, nil
}

func applyOutput(cfg home.Config, date string, out ConsolidateOutput, rep *Report) {
	entries, review, errs := memory.Apply(cfg.MemoryDir, date, out.FactOps, cfg.Sleep.MaxFactOps)
	rep.Facts = entries
	for _, e := range errs {
		rep.FactErrors = append(rep.FactErrors, e.Error())
	}
	for _, e := range entries {
		msg := fmt.Sprintf("chore(memory): %s %s\n\n%s", e.Op, e.File, e.Reason)
		if _, err := gitx.Commit(home.Dir(), []string{filepath.Join("journal", "facts", e.ID+".json")}, msg); err != nil {
			rep.Failures = append(rep.Failures, "commit fact "+e.ID+": "+err.Error())
		}
	}
	var items []proposal.Input
	for _, p := range out.ProfileProposals {
		items = append(items, proposal.Input{Kind: proposal.Profile, Title: p.Title, Section: p.Section, Text: p.Text, Reason: p.Reason, Evidence: p.Evidence})
	}
	for _, p := range out.SkillProposals {
		items = append(items, proposal.Input{Kind: proposal.Skill, Title: p.Title, Skill: p.Skill, Text: p.Text, Reason: p.Reason, Evidence: p.Evidence})
	}
	for _, op := range review {
		items = append(items, proposal.Input{Kind: proposal.Fact, Title: "retire " + op.File, Op: &op,
			Text: "从 auto-memory 移除 " + op.File + "（归档到 archive/facts，可用 jarvis fact revert 恢复）", Reason: op.Reason, Evidence: op.Evidence})
	}
	ids, err := proposal.Write(date, items)
	rep.Proposals = append(rep.Proposals, ids...)
	if err != nil {
		rep.Failures = append(rep.Failures, "proposals: "+err.Error())
	}
	for _, u := range out.TaskUpdates {
		_, err := task.Update(u.TaskID, func(t *task.Task) error {
			t.Status.Notes = append(t.Status.Notes, task.Note{At: home.Stamp(), By: "sleep", Text: redact.String(u.Note)})
			return nil
		})
		if err != nil {
			rep.Failures = append(rep.Failures, "task update "+u.TaskID+": "+err.Error())
			continue
		}
		rep.TaskNotes++
	}
	rep.Summary = redact.String(out.DaySummary)
}

// finish writes SUMMARY.md and report.json, then commits the night.
func finish(rep *Report) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s 睡眠整理\n\n%s\n\n## 统计\n\n", rep.Date, rep.Summary)
	fmt.Fprintf(&b, "- 会话：候选 %d，整理 %d，episode %d\n", rep.Candidates, rep.Selected, len(rep.Episodes))
	fmt.Fprintf(&b, "- 结果分布：%v\n- 记忆变更：%d（拒绝 %d）\n- 提案：%d\n- 任务备注：%d\n- 便条：%d\n", rep.Outcomes, len(rep.Facts), len(rep.FactErrors), len(rep.Proposals), rep.TaskNotes, rep.Inbox)
	fmt.Fprintf(&b, "- 用量：%d tokens，$%.2f\n", rep.Tokens, rep.CostUSD)
	for _, f := range rep.Failures {
		fmt.Fprintf(&b, "- ⚠️ %s\n", f)
	}
	if err := home.WriteFile(filepath.Join(Dir(rep.Date), "SUMMARY.md"), []byte(b.String())); err != nil {
		return err
	}
	if err := home.WriteJSON(filepath.Join(workDir(rep.Date), "report.json"), rep); err != nil {
		return err
	}
	if err := task.WriteIndex(); err != nil {
		return err
	}
	_, err := gitx.Commit(home.Dir(), []string{filepath.Join("episodes", rep.Date), "proposals", "tasks", "journal", "playbooks"}, "chore(sleep): digest "+rep.Date)
	return err
}

// LoadReport reads a night's report.json.
func LoadReport(date string) (*Report, error) {
	raw, err := os.ReadFile(filepath.Join(workDir(date), "report.json"))
	if err != nil {
		return nil, err
	}
	var r Report
	return &r, json.Unmarshal(raw, &r)
}

func inboxPath() string { return home.Path("state", "inbox.jsonl") }

func readInbox() ([]string, error) {
	f, err := os.Open(inboxPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var it struct{ At, Kind, Task, Text string }
		if json.Unmarshal(sc.Bytes(), &it) != nil {
			continue
		}
		out = append(out, redact.String(fmt.Sprintf("- [inbox %s %s] %s %s", it.At, it.Kind, it.Task, it.Text)))
	}
	return out, sc.Err()
}

func archiveInbox(date string) error {
	if _, err := os.Stat(inboxPath()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	dst := home.Path("state", "inbox", date+".jsonl")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(inboxPath(), dst)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
