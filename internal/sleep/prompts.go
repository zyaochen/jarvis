package sleep

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zyaochen/jarvis/internal/memory"
	"github.com/zyaochen/jarvis/internal/sessions"
)

const episodeSchema = `{"type":"object","additionalProperties":false,
"required":["title","goal","outcome","summary","user_corrections","preferences","pitfalls","open_items","artifacts","reusable_workflow"],
"properties":{
 "title":{"type":"string"},
 "goal":{"type":"string"},
 "outcome":{"type":"string","enum":["done","partial","failed","abandoned","unknown"]},
 "summary":{"type":"string"},
 "user_corrections":{"type":"array","items":{"type":"string"}},
 "preferences":{"type":"array","items":{"type":"string"}},
 "pitfalls":{"type":"array","items":{"type":"string"}},
 "open_items":{"type":"array","items":{"type":"string"}},
 "artifacts":{"type":"array","items":{"type":"string"}},
 "reusable_workflow":{"type":"string"}}}`

// Episode is the structured debrief of one session.
type Episode struct {
	ID               string   `json:"id"`
	Client           string   `json:"client"`
	Cwd              string   `json:"cwd"`
	Title            string   `json:"title"`
	Goal             string   `json:"goal"`
	Outcome          string   `json:"outcome"`
	Summary          string   `json:"summary"`
	UserCorrections  []string `json:"user_corrections"`
	Preferences      []string `json:"preferences"`
	Pitfalls         []string `json:"pitfalls"`
	OpenItems        []string `json:"open_items"`
	Artifacts        []string `json:"artifacts"`
	ReusableWorkflow string   `json:"reusable_workflow"`
}

func debriefPrompt(s sessions.Session) string {
	return fmt.Sprintf(`你在做「睡眠整理」的第一步：把一次人机协作会话压成一条事实记录。只根据下面的对话，不要推测。

规则：
- user_corrections：用户明确纠正 agent 的地方（原话要点）。这是最重要的信号，没有就给空数组。
- preferences：用户明确表达的偏好或要求（不是 agent 的做法）。
- pitfalls：踩过的坑及确认过的原因。
- open_items：会话结束时仍未完成或待用户决定的事。
- artifacts：产物路径、链接、commit、MR。
- reusable_workflow：如果这是一个会重复出现的工作流程，一句话描述步骤；否则空字符串。
- 不写任何密钥、token、IP；对话里已打码的保持打码。
- 用中文，简洁。

会话来源：%s，工作目录：%s，标题：%s

<transcript>
%s
</transcript>`, s.Client, s.Cwd, s.Title, s.Text)
}

const consolidateSchema = `{"type":"object","additionalProperties":false,
"required":["fact_ops","profile_proposals","skill_proposals","task_updates","day_summary"],
"properties":{
 "fact_ops":{"type":"array","items":{"type":"object","additionalProperties":false,
   "required":["op","name","file","type","title","description","body","reason","evidence"],
   "properties":{"op":{"type":"string","enum":["add","update","supersede","retire"]},"name":{"type":"string"},"file":{"type":"string"},
   "type":{"type":"string","enum":["user","feedback","project","reference"]},"title":{"type":"string"},"description":{"type":"string"},
   "body":{"type":"string"},"reason":{"type":"string"},"evidence":{"type":"array","items":{"type":"string"}}}}},
 "profile_proposals":{"type":"array","items":{"type":"object","additionalProperties":false,
   "required":["title","section","text","reason","evidence"],
   "properties":{"title":{"type":"string"},"section":{"type":"string"},"text":{"type":"string"},"reason":{"type":"string"},"evidence":{"type":"array","items":{"type":"string"}}}}},
 "skill_proposals":{"type":"array","items":{"type":"object","additionalProperties":false,
   "required":["title","skill","text","reason","evidence"],
   "properties":{"title":{"type":"string"},"skill":{"type":"string"},"text":{"type":"string"},"reason":{"type":"string"},"evidence":{"type":"array","items":{"type":"string"}}}}},
 "task_updates":{"type":"array","items":{"type":"object","additionalProperties":false,
   "required":["task_id","note"],"properties":{"task_id":{"type":"string"},"note":{"type":"string"}}}},
 "day_summary":{"type":"string"}}}`

// ConsolidateOutput mirrors consolidateSchema.
type ConsolidateOutput struct {
	FactOps          []memory.Op       `json:"fact_ops"`
	ProfileProposals []profileProposal `json:"profile_proposals"`
	SkillProposals   []skillProposal   `json:"skill_proposals"`
	TaskUpdates      []struct {
		TaskID string `json:"task_id"`
		Note   string `json:"note"`
	} `json:"task_updates"`
	DaySummary string `json:"day_summary"`
}

type profileProposal struct {
	Title    string   `json:"title"`
	Section  string   `json:"section"`
	Text     string   `json:"text"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

type skillProposal struct {
	Title    string   `json:"title"`
	Skill    string   `json:"skill"`
	Text     string   `json:"text"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

// consolidateInput is everything the consolidation model sees.
type consolidateInput struct {
	Date      string
	Episodes  []Episode
	Inbox     []string
	Profile   string
	Facts     string
	OpenTasks []string
	Rejected  []string
	Doctor    []string // weekly skills doctor reports

	RecallSince string // when the recall log starts
}

func consolidatePrompt(in consolidateInput) string {
	eps, _ := json.MarshalIndent(in.Episodes, "", " ") // plain structs always marshal
	var b strings.Builder
	fmt.Fprintf(&b, `你是 Jarvis 的「睡眠整理」：把 %s 这一天的会话记录消化成长期记忆的增量。像睡眠一样：保留反复出现、被用户确认的东西，丢掉一次性的细节。

## 输出要求
1. fact_ops —— 长期记忆变更（每条一个文件）。门槛很高：
   - 只收「以后的会话需要知道、且无法从代码/git/文档直接查到」的东西：用户的纠正与偏好（feedback）、用户画像（user）、进行中项目的约束与决定（project）、外部资源指针（reference）。
   - 必须有证据：被用户明确纠正过，或在 ≥2 个 episode 里出现；evidence 填 episode id 或 inbox。
   - 你只看得到已有事实的目录，看不到正文，所以**不能改写已有事实**：
     - add：新事实。name 用 kebab-case 英文 slug（不要带类型前缀），file 留空，description 一行，body 写事实本身；feedback/project 类在 body 里加 **Why:** 和 **How to apply:** 两行。
     - update：给已有事实**追加**新信息。file 填已有文件名；body 只写要追加的 1–5 行新内容，不要复述原文；description 不会被修改。
     - supersede：今天的证据明确推翻了某条已有事实（用户改了主意、做法换了）。file 填被推翻的旧文件名，name/type/title/description/body 按 add 写新事实；旧事实标记失效、移出 MEMORY.md 索引但不删除，可撤销。只在能指出哪句话推翻了旧事实时用，reason 写清。
     - retire：事实已过时且没有替代。file 填文件名，reason 写依据；不会直接生效，而是变成提案等用户批准。已有事实后面标了召回次数；召回记录开始得够久（见下）、却从没被召回过、又不是用户偏好类的事实，可以考虑 retire。
   - 先看「已有事实」：主题已存在就 update 追加，不要 add 重复的。不写密钥、IP、个人隐私。
   - 宁缺毋滥：没有达到门槛就给空数组。
2. profile_proposals —— 对 PROFILE.md（用户画像与工作偏好）的修改建议，需要人批准。section 用已有小节名或新小节名，text 是一条要加入的要点。
3. skill_proposals —— 值得沉淀成 skill 或修改已有 skill 的重复工作流（证据要 ≥2 次），需要人批准。skill 填建议的 skill 名。
4. task_updates —— 只针对下面「未关闭任务」里的 id，写当天的进展或阻塞。
5. day_summary —— 一段中文 Markdown：今天做成了什么、卡在哪、明天最该先做什么（≤12 行）。

不要重复提出已被拒绝的提案（见「被拒绝的提案」）。

`, in.Date)
	section := func(title, body string) {
		if strings.TrimSpace(body) == "" {
			body = "(无)"
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", title, body)
	}
	section("PROFILE.md", in.Profile)
	section("已有事实（文件名 [类型] 名称 — 描述；召回记录始于 "+orDash(in.RecallSince)+"）", in.Facts)
	section("未关闭任务", strings.Join(in.OpenTasks, "\n"))
	section("被拒绝的提案（不要再提）", strings.Join(in.Rejected, "\n"))
	section("用户留给今晚的便条（jarvis note，权重高）", strings.Join(in.Inbox, "\n"))
	if len(in.Doctor) > 0 {
		section("本周 skills doctor 报告（skill_proposals 的证据来源；只提有 transcript 证据的）", strings.Join(in.Doctor, "\n\n"))
	}
	section("今天的 episodes", string(eps))
	return b.String()
}

func orDash(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return "（尚无记录）"
}
