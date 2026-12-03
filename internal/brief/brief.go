// Package brief composes the morning brief and sends it as a Feishu DM.
package brief

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/redact"
	"github.com/zyaochen/jarvis/internal/sleep"
	"github.com/zyaochen/jarvis/internal/task"
)

// Compose builds the brief for the night of date.
func Compose(date string) (string, error) {
	rep, err := sleep.LoadReport(date)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Jarvis 晨报 · %s**\n\n", date)
	if rep == nil {
		b.WriteString("昨晚没有睡眠整理记录（`jarvis sleep` 未运行或失败，查看 state/logs/sleep.log）。\n\n")
	} else {
		writeNight(&b, rep)
	}
	if err := writeTasks(&b); err != nil {
		return "", err
	}
	if err := writeProposals(&b); err != nil {
		return "", err
	}
	b.WriteString("\n派任务：在 weaverbird 里开 thread，`/cwd jarvis` 后直接说需求。批提案、放行 G3、合入 skill 改动都在电脑终端执行上面写的 jarvis 命令。\n")
	return redact.String(b.String()), nil
}

func writeNight(b *strings.Builder, rep *sleep.Report) {
	if s := strings.TrimSpace(rep.Summary); s != "" {
		fmt.Fprintf(b, "%s\n\n", s)
	}
	fmt.Fprintf(b, "**整理**：%d 个会话 → %d 条 episode；结果 %s；用量 %d tokens / $%.2f\n\n",
		rep.Selected, len(rep.Episodes), outcomes(rep.Outcomes), rep.Tokens, rep.CostUSD)
	if len(rep.Facts) > 0 {
		b.WriteString("**记忆变更（已生效，可撤销）**\n")
		for _, f := range rep.Facts {
			fmt.Fprintf(b, "- %s `%s` — %s　撤销：`jarvis fact revert %s`\n", f.Op, f.File, oneLine(f.Reason, 80), f.ID)
		}
		b.WriteString("\n")
	}
	if len(rep.Playbooks) > 0 {
		fmt.Fprintf(b, "**新沉淀的做法**：%s（`jarvis playbook list`；总管召回时会用上）\n\n", strings.Join(rep.Playbooks, "，"))
	}
	if len(rep.Expired) > 0 {
		fmt.Fprintf(b, "**过期作废的提案**：%d 条（挂了太久没处理，今后不再重复提）\n\n", len(rep.Expired))
	}
	if len(rep.SkillsDoctor) > 0 {
		b.WriteString("**技能体检**\n")
		for _, s := range rep.SkillsDoctor {
			fmt.Fprintf(b, "- %s\n", s)
		}
		b.WriteString("\n")
	}
	if len(rep.Failures)+len(rep.FactErrors) > 0 {
		b.WriteString("**问题（如实）**\n")
		for _, f := range append(append([]string{}, rep.Failures...), rep.FactErrors...) {
			fmt.Fprintf(b, "- %s\n", oneLine(f, 200))
		}
		b.WriteString("\n")
	}
}

func writeTasks(b *strings.Builder) error {
	tasks, err := task.List()
	if err != nil {
		fmt.Fprintf(b, "_任务台账读取有错：%s_\n\n", oneLine(err.Error(), 120))
	}
	var waiting, open []string
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		switch {
		case !t.Pending():
		case t.Status.State == task.AwaitingHuman:
			note := ""
			if n := len(t.Status.Notes); n > 0 {
				note = " — " + oneLine(t.Status.Notes[n-1].Text, 120)
			}
			waiting = append(waiting, fmt.Sprintf("- `%s` %s%s", t.ID, t.Title(), note))
		default:
			open = append(open, fmt.Sprintf("- [%s] `%s` %s", t.Status.State, t.ID, t.Title()))
		}
	}
	if len(waiting) > 0 {
		fmt.Fprintf(b, "**等你决定（%d）**\n%s\n\n", len(waiting), strings.Join(waiting, "\n"))
	}
	if len(open) > 0 {
		if len(open) > 10 {
			open = append(open[:10], fmt.Sprintf("- …另 %d 个", len(open)-10))
		}
		fmt.Fprintf(b, "**进行中（%d）**\n%s\n\n", len(open), strings.Join(open, "\n"))
	}
	return nil
}

func writeProposals(b *strings.Builder) error {
	pending, err := proposal.List("pending")
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	// Newest first, three at most: a long list is a list nobody reads; the
	// rest expire on their own (sleep.proposal_ttl_days).
	fmt.Fprintf(b, "**待批提案（%d）**\n", len(pending))
	for i := len(pending) - 1; i >= 0 && i >= len(pending)-3; i-- {
		p := pending[i]
		fmt.Fprintf(b, "- `%s` [%s] %s　批准：`jarvis proposal apply %s`\n", p.ID, p.Kind, p.Title, p.ID)
	}
	if len(pending) > 3 {
		fmt.Fprintf(b, "- …另 %d 条：`jarvis proposal list`\n", len(pending)-3)
	}
	b.WriteString("\n")
	return nil
}

func outcomes(m map[string]int) string {
	var parts []string
	for _, k := range []string{"done", "partial", "failed", "abandoned", "unknown"} {
		if m[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, "，")
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Save writes the brief next to the night's episodes.
func Save(date, text string) (string, error) {
	path := filepath.Join(sleep.Dir(date), "BRIEF.md")
	if err := home.WriteFile(path, []byte(text)); err != nil {
		return path, err
	}
	rel, err := filepath.Rel(home.Dir(), path)
	if err != nil {
		return path, err
	}
	_, err = gitx.Commit(home.Dir(), []string{rel}, "chore(brief): "+date)
	return path, err
}

// Send delivers text as a Feishu DM through lark-cli. key makes the send
// idempotent ("brief-<date>", "tick-<stamp>"); dryRun prints the request only.
func Send(ctx context.Context, cfg home.Config, key, text string, dryRun bool) (string, error) {
	if cfg.Brief.UserID == "" {
		return "", errors.New("brief.user_id is empty in jarvis.json (run `jarvis init` after `lark-cli auth login`)")
	}
	args := []string{"im", "+messages-send", "--user-id", cfg.Brief.UserID, "--markdown", "-",
		"--idempotency-key", "jarvis-" + key}
	if cfg.Brief.As != "" {
		args = append(args, "--as", cfg.Brief.As)
	}
	if dryRun {
		args = append(args, "--dry-run")
	}
	cmd := exec.CommandContext(ctx, "lark-cli", args...)
	cmd.Stdin = strings.NewReader(text)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("lark-cli send failed: %w: %s", err, oneLine(out.String(), 400))
	}
	return out.String(), nil
}

// Notify appends text to state/logs/notify.log and, when a recipient is
// configured, sends it. Without one the log is the only delivery.
func Notify(ctx context.Context, cfg home.Config, key, text string) (sent bool, err error) {
	text = redact.String(text)
	path := home.Path("state", "logs", "notify.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false, err
	}
	_, werr := fmt.Fprintf(f, "--- %s %s\n%s\n", home.Stamp(), key, text)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil || cfg.Brief.UserID == "" {
		return false, werr
	}
	_, err = Send(ctx, cfg, key, text, false)
	return err == nil, err
}
