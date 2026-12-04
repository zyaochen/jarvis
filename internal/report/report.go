// Package report turns the task ledger into the numbers that say whether
// Jarvis is actually getting better: first-pass green, rework, human
// interventions and cost per task.
package report

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/task"
)

// Metrics over a window of tasks.
type Metrics struct {
	Since              string  `json:"since"`
	Tasks              int     `json:"tasks"`
	Done               int     `json:"done"`
	Failed             int     `json:"failed"`
	Open               int     `json:"open"`
	Verified           int     `json:"with_verify"`
	FirstPassGreen     int     `json:"first_pass_green"`
	RedBeforeGreen     int     `json:"red_before_green"`
	HumanInterventions int     `json:"human_interventions"`
	ClaimedWithoutGate int     `json:"done_without_green"`
	Runs               int     `json:"runs"`
	FailedRuns         int     `json:"failed_runs"`
	Tokens             int     `json:"tokens"`
	CostUSD            float64 `json:"cost_usd"`
}

// Compute aggregates tasks created in the last days (evals excluded unless asked).
func Compute(days int, includeEvals bool) (Metrics, error) {
	since := home.Now().AddDate(0, 0, -days)
	m := Metrics{Since: since.Format("2006-01-02")}
	tasks, err := task.List()
	for _, t := range tasks {
		created, perr := time.Parse(time.RFC3339, t.Status.Created)
		if perr != nil || created.Before(since) {
			continue
		}
		if !includeEvals && strings.HasPrefix(t.ID, "eval-") {
			continue
		}
		add(&m, t)
	}
	return m, err
}

// ComputeBy is Compute split by one variant key. A task belongs to the
// variant of its first run, when its plan was made; tasks without runs, or
// with runs from before variants were recorded, fall under "unknown".
func ComputeBy(days int, includeEvals bool, key string) (map[string]Metrics, error) {
	switch key {
	case "jarvis", "director", "profile", "playbook":
	default:
		return nil, fmt.Errorf("--by must be jarvis, director, profile or playbook, got %q", key)
	}
	since := home.Now().AddDate(0, 0, -days)
	out := map[string]Metrics{}
	tasks, err := task.List()
	for _, t := range tasks {
		created, perr := time.Parse(time.RFC3339, t.Status.Created)
		if perr != nil || created.Before(since) || !includeEvals && task.IsEval(t.ID) {
			continue
		}
		v := "unknown"
		if len(t.Status.Runs) > 0 {
			if got, ok := t.Status.Runs[0].Variant[key]; ok {
				v = got
			} else if key == "playbook" && t.Status.Runs[0].Variant != nil {
				v = "none"
			}
		}
		m := out[v]
		m.Since = since.Format("2006-01-02")
		add(&m, t)
		out[v] = m
	}
	return out, err
}

// MarkdownBy renders one row per variant value.
func MarkdownBy(groups map[string]Metrics, key string, days int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Jarvis · 近 %d 天按 %s 分组**\n\n", days, key)
	fmt.Fprintf(&b, "| %s | 任务 | 一次过验收 | 返工/任务 | 介入/任务 | 成本/任务 |\n|---|---|---|---|---|---|\n", key)
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := groups[k]
		fmt.Fprintf(&b, "| %s | %d | %s（%d/%d） | %.1f | %.2f | $%.2f |\n", k, m.Tasks, pct(m.FirstPassGreen, m.Verified), m.FirstPassGreen, m.Verified,
			per(float64(m.RedBeforeGreen), m.Verified), per(float64(m.HumanInterventions), m.Tasks), per(m.CostUSD, m.Tasks))
	}
	b.WriteString("\n口径：任务归到它第一次 run 时的版本；样本少时差异不可信，比较前先看任务数。\n")
	return b.String()
}

func add(m *Metrics, t *task.Task) {
	m.Tasks++
	switch t.Status.State {
	case task.Done:
		m.Done++
		if v := t.LastVerify(); v == nil || !v.Green {
			m.ClaimedWithoutGate++
		}
	case task.Failed, task.Cancelled:
		m.Failed++
	default:
		m.Open++
	}
	if len(t.Status.Verifies) > 0 {
		m.Verified++
		if t.Status.Verifies[0].Green {
			m.FirstPassGreen++
		}
		for _, v := range t.Status.Verifies {
			if v.Green {
				break
			}
			m.RedBeforeGreen++
		}
	}
	m.HumanInterventions += t.Status.HumanInterventions
	for _, r := range t.Status.Runs {
		m.Runs++
		if !r.OK {
			m.FailedRuns++
		}
		m.Tokens += r.TokensIn + r.TokensOut
		m.CostUSD += r.CostUSD
	}
}

func pct(a, b int) string {
	if b == 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", 100*float64(a)/float64(b))
}

func per(a float64, b int) float64 {
	if b == 0 {
		return 0
	}
	return a / float64(b)
}

// Markdown renders metrics for the terminal or Feishu.
func Markdown(m Metrics, days int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Jarvis 周报 · 近 %d 天（自 %s）**\n\n", days, m.Since)
	fmt.Fprintf(&b, "| 指标 | 数值 |\n|---|---|\n")
	fmt.Fprintf(&b, "| 任务数 | %d（完成 %d / 失败或取消 %d / 进行中 %d） |\n", m.Tasks, m.Done, m.Failed, m.Open)
	fmt.Fprintf(&b, "| 一次过验收率 | %s（%d/%d 个有验收的任务） |\n", pct(m.FirstPassGreen, m.Verified), m.FirstPassGreen, m.Verified)
	fmt.Fprintf(&b, "| 返工（变绿前的红次数） | %d，平均 %.1f 次/任务 |\n", m.RedBeforeGreen, per(float64(m.RedBeforeGreen), m.Verified))
	fmt.Fprintf(&b, "| 需要我介入 | %d 次，平均 %.2f 次/任务 |\n", m.HumanInterventions, per(float64(m.HumanInterventions), m.Tasks))
	fmt.Fprintf(&b, "| 未经绿灯就标完成 | %d |\n", m.ClaimedWithoutGate)
	fmt.Fprintf(&b, "| worker 调用 | %d（失败 %d） |\n", m.Runs, m.FailedRuns)
	fmt.Fprintf(&b, "| 用量 | %d tokens，$%.2f；每任务 %.0f tokens / $%.2f |\n", m.Tokens, m.CostUSD, per(float64(m.Tokens), m.Tasks), per(m.CostUSD, m.Tasks))
	b.WriteString("\n口径：一次过 = 第一次 `jarvis verify` 即绿；介入 = 任务进入 awaiting_human 的次数；成本来自各 worker 的 result 事件（经 llm-relay 的非 Anthropic 模型按 Claude Code 价目估算，仅供趋势对比）。\n")
	return b.String()
}
