package sleep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/playbook"
	"github.com/zyaochen/jarvis/internal/proposal"
	"github.com/zyaochen/jarvis/internal/runner"
	"github.com/zyaochen/jarvis/internal/task"
)

const distillSchema = `{"type":"object","additionalProperties":false,"required":["drafts"],
"properties":{"drafts":{"type":"array","items":{"type":"object","additionalProperties":false,
 "required":["op","name","title","when","kind","steps","acceptance","pitfalls","task_ids"],
 "properties":{"op":{"type":"string","enum":["new","update"]},"name":{"type":"string"},"title":{"type":"string"},
 "when":{"type":"string"},"kind":{"type":"string"},
 "steps":{"type":"array","items":{"type":"string"}},"acceptance":{"type":"array","items":{"type":"string"}},
 "pitfalls":{"type":"array","items":{"type":"string"}},"task_ids":{"type":"array","items":{"type":"string"}}}}}}}`

// maxDistill caps how many finished tasks one night reads.
const maxDistill = 5

func distilledPath() string { return home.Path("state", "distilled.json") }

// growPlaybooks turns tasks that went green since last night into playbooks,
// then proposes a skill for any playbook that keeps winning.
func growPlaybooks(ctx context.Context, cfg home.Config, date string, rep *Report) {
	tasks, err := task.List()
	if err != nil {
		rep.Failures = append(rep.Failures, "playbooks: task list: "+err.Error())
	}
	if err := distill(ctx, cfg, date, tasks, rep); err != nil {
		rep.Failures = append(rep.Failures, "playbooks: "+err.Error())
	}
	if err := promote(cfg, date, tasks, rep); err != nil {
		rep.Failures = append(rep.Failures, "playbook promotion: "+err.Error())
	}
}

// worthDistilling: a task that took more than one worker or more than one
// verify had something to learn; a one-shot task is its own playbook.
func worthDistilling(t *task.Task) bool {
	return t.Status.State == task.Done && !task.IsEval(t.ID) && (len(t.Status.Runs) >= 2 || len(t.Status.Verifies) >= 2)
}

func distill(ctx context.Context, cfg home.Config, date string, tasks []*task.Task, rep *Report) error {
	seen := map[string]string{}
	if err := readJSON(distilledPath(), &seen); err != nil {
		return err
	}
	var picked []*task.Task
	for _, t := range tasks {
		if seen[t.ID] == "" && worthDistilling(t) && len(picked) < maxDistill {
			picked = append(picked, t)
		}
	}
	if len(picked) == 0 {
		return nil
	}
	pbs, err := playbook.List()
	if err != nil {
		return err
	}
	res, err := runner.Run(ctx, cfg, runner.Spec{
		Preset: cfg.Sleep.ConsolidatePreset, Effort: "medium", Role: "distill", Prompt: distillPrompt(picked, pbs),
		Cwd: scratch(), Schema: distillSchema, Bare: true, NoPersist: true, NoTools: true,
		Timeout: 20 * time.Minute, OutDir: workDir(date), Name: "distill",
	})
	rep.Tokens += res.Tokens()
	rep.CostUSD += res.CostUSD
	if err != nil {
		return err
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	var out struct {
		Drafts []playbook.Draft `json:"drafts"`
	}
	if err := decode(res, &out); err != nil {
		return err
	}
	for _, d := range out.Drafts {
		if _, err := playbook.Save(d, date); err != nil {
			rep.Failures = append(rep.Failures, "playbook "+d.Name+": "+err.Error())
			continue
		}
		rep.Playbooks = append(rep.Playbooks, d.Op+" "+d.Name)
	}
	for _, t := range picked {
		seen[t.ID] = date
	}
	return home.WriteJSON(distilledPath(), seen)
}

func distillPrompt(tasks []*task.Task, pbs []*playbook.Playbook) string {
	var b strings.Builder
	b.WriteString(`你在做「睡眠整理」的套路沉淀：下面是最近验收通过、但过程不止一步的任务。把能复用的做法写成 playbook，供总管下次遇到同类需求时直接照做。

规则：
- 只写会再次出现的做法。一次性的、只对这个仓库这个文件成立的细节不写；整批任务都没有可复用的做法就返回空数组。
- 已有 playbook 覆盖同类需求时用 op=update 并沿用它的 name，写出合并后的完整步骤（会整体替换旧正文，git 留有旧版）；否则 op=new，name 用 kebab-case 英文。
- when：一句话写清适用的需求长什么样（会被检索，用用户会说的词）。
- steps：3–8 步，每步写角色与 preset/effort（如「builder · ccm/medium：…」），以及交接物。
- acceptance：这类任务的机械验收命令写法（命令原文或模板）。
- pitfalls：从验收红、复核意见、返工里确认过的坑；没有就空数组。
- task_ids：这个 playbook 来自哪些任务。不写密钥、私有网络地址、人名。

`)
	fmt.Fprintf(&b, "## 已有 playbook\n\n%s\n", orNone(playbook.Catalog(pbs)))
	for _, t := range tasks {
		fmt.Fprintf(&b, "## 任务 %s\n\n", t.ID)
		for _, f := range []string{"TASK.md", "PLAN.md"} {
			if raw, err := os.ReadFile(filepath.Join(t.Dir, f)); err == nil {
				fmt.Fprintf(&b, "### %s\n\n%s\n\n", f, clip(string(raw), 3000))
			}
		}
		b.WriteString("### worker 调用\n\n")
		for _, r := range t.Status.Runs {
			fmt.Fprintf(&b, "- #%d %s %s/%s effort=%s ok=%v tokens=%d\n", r.N, r.Role, r.Preset, r.Family, r.Effort, r.OK, r.TokensIn+r.TokensOut)
			if raw, err := os.ReadFile(filepath.Join(t.Dir, "runs", fmt.Sprintf("%d-%s.md", r.N, r.Role))); err == nil {
				fmt.Fprintf(&b, "  结尾汇报：%s\n", clip(strings.Join(strings.Fields(string(raw)), " "), 800))
			}
		}
		b.WriteString("\n### 验收\n\n")
		for i, v := range t.Status.Verifies {
			var red []string
			for _, c := range v.Commands {
				if c.Exit != 0 {
					red = append(red, fmt.Sprintf("`%s` exit %d: %s", c.Cmd, c.Exit, clip(c.Tail, 300)))
				}
			}
			fmt.Fprintf(&b, "- 第 %d 次 green=%v %s\n", i+1, v.Green, strings.Join(red, "; "))
			if v.LLM != nil && len(v.LLM.Findings) > 0 {
				fmt.Fprintf(&b, "  verifier %s: %s\n", v.LLM.Verdict, clip(strings.Join(v.LLM.Findings, " / "), 600))
			}
		}
		fmt.Fprintf(&b, "\n总结：%s\n\n", t.Status.Summary)
	}
	return b.String()
}

// promote proposes a skill for each playbook that won at least
// sleep.playbook_min_wins tasks and never failed one.
func promote(cfg home.Config, date string, tasks []*task.Task, rep *Report) error {
	pbs, err := playbook.List()
	if err != nil {
		return err
	}
	scores := playbook.Score(tasks)
	for _, p := range pbs {
		s := scores[p.Name]
		if p.Promoted != "" || s.Fails > 0 || s.Wins < max(1, cfg.Sleep.PlaybookMinWins) {
			continue
		}
		ids, err := proposal.Write(date, []proposal.Input{{
			Kind: proposal.Skill, Skill: p.Name, Title: "把 playbook " + p.Name + " 升级成 skill",
			Text: fmt.Sprintf("playbook `%s`（%s）已在 %d 个任务里照做并全部验收通过，值得写成正式 skill。适用：%s\n\n%s",
				p.Name, p.Title, s.Wins, p.When, strings.TrimSpace(p.Body)),
			Reason:   fmt.Sprintf("用过 %d 次，%d 次验收通过，0 次失败", s.Uses, s.Wins),
			Evidence: s.Tasks,
		}})
		if err != nil {
			return err
		}
		rep.Proposals = append(rep.Proposals, ids...)
		if err := playbook.MarkPromoted(p.Name, ids[0]); err != nil {
			return err
		}
	}
	return nil
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(无)\n"
	}
	return s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// readJSON fills v from path; a missing file leaves v as is.
func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
