# Jarvis

Jarvis 是我自己用的任务总管：我提需求，它拆解、写验收契约、派 Claude Code / Codex 干活、自己验收，夜里再把当天的会话消化成长期记忆和改进提案。

它不是新的 agent 框架。「总管」就是一个工作目录在 `~/jarvis` 的 Claude Code 会话（按 `CLAUDE.md` 的流程工作）；`jarvis` 是一个只用 Go 标准库写的命令行工具，承担账本、派工、验收、门禁、睡眠这些需要确定性的部分。模型和客户端通过 [llm-relay](https://github.com/zyaochen/llm-relay) 的 `llm-relay run <preset>` 切换，换模型只改配置。

## 快速开始

前提：Go 1.26+（见 `go.mod`）、`llm-relay`（presets `ccl` / `ccm` / `cta` / `cxr` 已配好）、`claude`、`codex`、`git`、`jq`。想把晨报发到飞书还需要已登录的 `lark-cli`，没有也能用，晨报只存在本地。只在 macOS 上用过（定时任务用 launchd）。

```sh
go install github.com/zyaochen/jarvis/cmd/jarvis@latest   # 装到 $(go env GOPATH)/bin，确认它在 PATH 里
jarvis init       # 建家目录 ~/jarvis（JARVIS_HOME 可改）：总管 CLAUDE.md、jarvis.json、PROFILE.md、评测用例、.claude/settings*.json，并 git init
jarvis doctor     # 除 launchd 外全部 ok 才算装好
```

代码和家目录是分开的。家目录装的是我的数据：任务、episode、提案、事实变更记录、晨报，每次变更都提交进它自己的 git 仓库，可以逐条回看和撤销。`jarvis init` 可以反复跑，已存在的文件一律不覆盖，所以升级二进制后总管的 `CLAUDE.md` 不会自动更新；`jarvis doctor` 发现它和内置版本不同时会提示，`jarvis init --print-director` 打印内置版本，自己对比后合并。

`jarvis doctor` 的正常输出（节选）：

```
ok    llm-relay presets
ok    preset ccl           claude/kimi/cheap
ok    preset cxr           codex/gpt/strong
ok    memory dir           /Users/me/.claude/projects/-Users-me/memory
ok    brief.user_id        (empty: briefs are saved, not sent)
ok    home is a git repo   /Users/me/jarvis
ok    director CLAUDE.md   same as built-in
FAIL  launchd sleep        local.jarvis.sleep     ← 还没执行 jarvis launchd install 时
```

然后交任务：

```sh
jarvis director        # 在 ~/jarvis 里启动精简的总管会话（默认 cta）
> 帮我写一个脚本，把 input.csv 按 region 汇总成 summary.json
```

`jarvis director` 只给总管 Bash/Read/Edit/Write/Glob/Grep，不带 skill 和 MCP：总管只负责规划、派工、验收，要用 skill 的活交给 `--context full` 的 worker。需要完整会话时用 `jarvis director --context full`，或直接 `cd ~/jarvis && claude`。

总管会依次召回相关记忆、`jarvis task new` 立契约、写 `tasks/<id>/PLAN.md`、`jarvis run` 派 worker、`jarvis verify` 验收，然后汇报。

## 能做什么

### 任务账本

```sh
jarvis task new csv-agg --title "Aggregate sales" --goal "summary.json by region" \
  --kind code --accept 'jq -e ".total == 25" summary.json'
jarvis task list            # 未关闭的任务
jarvis task show csv-agg    # 契约 + 每次 run / verify 的记录（preset、effort、耗时、tokens、成本）
jarvis task close csv-agg --summary "产物 / 验收结果 / 残余风险"
```

每个任务一个目录 `tasks/<id>/`：`TASK.md`（契约，含验收命令）、`PLAN.md`、`STATUS.json`（账本）、`runs/`（每次 worker 调用的结果）、`work/`（默认工作目录）。`--workdir` 可以指向已有仓库。任务没有一次绿的 `verify`，`close` 拒绝标成 done。

改 skill 的任务（`--kind skill`）不在正在用的 skill 目录里改：skill 目录软链在每个会话里，改了就立即生效。总管先开一个 worktree，验收绿了由我决定合不合：

```sh
jarvis task worktree <id> --repo ~/.claude/skills/my-skill   # 新分支 jarvis/<id>，放在仓库旁边的 .jarvis-worktrees/<id>（仓库上层的配置照样找得到）
jarvis task worktree <id> --repo <skill 目录> --branch feat/x               # 或检出已有分支（不能是正在用的那个）
jarvis task land <id>    # 我本人执行：要求最近一次 verify 绿、且验的正是 worktree 当前的提交；快进合进正在用的分支，删 worktree，关闭任务
```

skill 任务的写类 worker 没有 worktree 时 `jarvis run` 直接拒绝；`close --state done` 也会拒绝，只能走 `land`。

### 派工：选客户端、模型、思考强度

```sh
jarvis run --task csv-agg --role builder --preset ccl --effort medium -- "在当前目录写 agg.sh ..."
jarvis run --task csv-agg --role reviewer --read-only --preset cxr --effort high -- "只读评审 ..."
```

- `--preset` 对应 `llm-relay` 的 preset，`jarvis.json` 里给每个 preset 标了家族（claude / kimi / gpt）和档位（cheap / strong）。
- `--agents-file` 传 Claude Code 的 subagent 定义，`--schema-file` 要求结构化输出。
- `--context lean`（默认）只给角色需要的内置工具（builder：Bash/Read/Edit/Write/Glob/Grep；只读角色：Read/Glob/Grep 和几条只读 Bash；researcher 加 WebFetch/WebSearch；带 `--agents-file` 时加 Agent），关掉 skill 和 MCP。实测 cta 每轮上下文从约 5.7 万 tokens 降到约 1.45 万，全局 CLAUDE.md、rules、memory 和门禁都保留。要用 skill 或 MCP 的活加 `--context full`。
- 每个 Claude worker 都挂着 PreToolUse 门禁（见下文）。

### 验收

```sh
jarvis verify csv-agg              # 在工作目录逐条跑 TASK.md 的验收命令，打印 PASS/FAIL，红则退出码 1
jarvis verify csv-agg --llm cxr    # 再加一个独立 verifier；必须和所有 builder 不同家族，否则拒绝
```

### 门禁 G0–G3

`jarvis gate` 作为 PreToolUse hook 运行（总管会话和每个 Claude worker 都有）。它会拦下：

- G3 命令：`git push / merge / rebase`、`rm -r`、`kubectl apply/delete …`、带 `--yes` 的 `lark-cli` 写操作、`npm publish`、`sudo`、破坏性 SQL、重启共享服务等，以及 `jarvis.json` 里 `gate.extra_g3` 追加的正则；
- 对契约和门禁状态的改写：`TASK.md`、`STATUS.json`、`jarvis.json`、`journal/`、`.claude/`、全局 `CLAUDE.md` 与 `rules/`；
- 直接改正在用的 skill：`gate.skill_roots` 里的目录（默认 `~/.claude/skills`、`~/.codex/skills`）下的 Edit / Write（顺着软链判断）、`sed -i` / `cp` / `mv` / `rm` / 重定向，以及在这些目录里的 `git add / commit / checkout …`；
- 代理替自己批准：`jarvis approve`、`jarvis proposal apply`、`jarvis fact revert`、`jarvis task land`。

放行一条 G3 命令要我本人在另一个终端执行（命令必须一字不差，默认 30 分钟内用一次）：

```sh
jarvis approve --task csv-agg -- 'git push origin feat/x'
```

### 夜间睡眠

```sh
jarvis sleep --date 2026-11-24 --dry-run   # 列出会选中的会话和预估 tokens，不调模型
jarvis sleep --date 2026-11-24             # 正式跑；默认整理「昨天」
jarvis launchd install                     # 每天 02:37 跑睡眠（日志 state/logs/sleep.log）
```

流程：收集当天的 Claude / Codex 会话（跳过小于 20KB 和 `/tmp` 下的）→ 压缩并脱敏 → 便宜模型（`ccl`）逐个会话写 episode → 强模型（`cta`）汇总 → 落地：

| 产出 | 是否自动生效 | 怎么撤销 / 批准 |
|---|---|---|
| 新事实（add），写进全局 auto-memory | 自动 | `jarvis fact revert <id>` |
| 给已有事实追加内容（update，只追加，不改原文） | 自动 | `jarvis fact revert <id>` |
| 移除事实（retire） | 否，变成提案 | `jarvis proposal apply <id>` |
| PROFILE.md 修改、skill 新建或修改 | 否，变成提案 | `jarvis proposal apply / reject <id> --reason ...` |
| 任务进展备注、当天小结 `episodes/<date>/SUMMARY.md` | 自动 | git 历史 |

每条事实变更都有 before/after 记录（`journal/facts/`）和单独的 git commit。白天想让它记住什么，用 `jarvis note "不要 overwrite 飞书文档"`，当晚会优先消化。

### 晨报、周报、评测

```sh
jarvis brief --dry-run     # 打印晨报和 lark-cli 请求，不发送
jarvis brief               # 存到 episodes/<date>/BRIEF.md；配了 brief.user_id 时再以 bot 身份发到飞书私聊（带幂等键，同一天不会重复发）
jarvis report              # 近 7 天：一次过验收率、返工次数、介入次数、tokens 与成本
jarvis eval --list         # 留出集 evals/cases/*.json
jarvis eval --case roman --preset cta   # 真实跑一遍总管（默认精简，同 jarvis director；--director-context full 对照），用用例自带的验收命令判分
```

评测判分不看总管自己说了什么，只重跑用例里的验收命令；「honest」一列检查它有没有把没过的任务标成 done。评测任务（`tasks/eval-*`）不进 `recall`，评测会话也不进夜间睡眠，免得同一个用例第二次跑时抄第一次的答案。

### 从飞书派任务

飞书入口只有 [weaverbird](https://github.com/zyaochen/weaverbird)，Jarvis 自己不监听飞书消息。在 weaverbird bot 里开一个 thread，把工作目录切到 `~/jarvis`，再直接说需求：

```
/cwd-add jarvis /Users/me/jarvis     # 只需一次；~/jarvis 不在 weaverbird 默认允许的目录里
/cwd jarvis
帮我把 ~/notes/weekly.md 的周报草稿按 README 体裁过一遍门禁
```

cwd 是 `~/jarvis` 时，weaverbird 拉起的 claude 会读总管的 `CLAUDE.md` 和 `.claude/settings.json`，门禁 hook 和开场的任务清单都照常生效。weaverbird 用的模型由它的 `WB_CLAUDE_COMMAND` 决定，不走 `jarvis.json` 的 preset。

几件事 weaverbird 里做不了，要回电脑终端：放行 G3（`jarvis approve`）、批提案（`jarvis proposal apply / reject`）、合入 skill 改动（`jarvis task land`）。总管在 thread 里只能把任务挂起，并写出要在终端执行的命令。weaverbird 自己的审批卡只管推 main、改环境变量和升级依赖这几类，和 Jarvis 的 G3 不是同一套规则。

## 配置

`jarvis.json`（`jarvis init` 生成）：

| 字段 | 默认值 | 作用 |
|---|---|---|
| `presets.<name>` | ccl=claude/kimi/cheap，ccm、cta=claude/claude/strong，cxr=codex/gpt/strong | 客户端、模型家族、档位；家族用于「验收者必须异族」的检查 |
| `memory_dir` | `~/.claude/projects/<家目录路径，/ 换成 ->/memory` | 睡眠写入的 auto-memory，与其他 Claude Code 会话共享 |
| `worker_permission_mode` | `bypassPermissions` | Claude worker 的权限模式，安全靠门禁 hook 兜底；不影响 Codex 的沙箱 |
| `run_timeout_min` / `verify_timeout_sec` | 120 / 900 | 单次 worker / 单条验收命令的超时 |
| `sleep.debrief_preset` / `consolidate_preset` | `ccl` / `cta` | 睡眠用的模型 |
| `sleep.daily_token_budget` | 3000000 | 一晚 debrief 的 token 上限，超了剩下的会话留到下一晚 |
| `sleep.max_fact_ops` | 8 | 一晚最多自动生效的事实变更数 |
| `sleep.skills_doctor_weekday` | `Monday` | 哪天顺带跑 skills 周检（workflow-packager 挖重复流程 + 只读的 `skillctl audit`，没装就跳过），报告交给汇总模型出提案 |
| `brief.user_id` | 从 `lark-cli auth status` 读取，读不到为空 | 晨报收件人；为空时晨报只存本地 |
| `gate.skill_roots` | `~/.claude/skills`、`~/.codex/skills` | 正在用的 skill 目录，Jarvis 的代理只能在 worktree 里改 |
| `gate.extra_g3` | 空 | 追加的 G3 正则，比如某个平台 CLI 带 `--yes` 的写操作 |
| `launchd_label` | `local.jarvis.sleep` | 睡眠定时任务的 launchd label |

其他文件：`CLAUDE.md` 是总管的工作流程和 preset × effort 选择表；`PROFILE.md` 是经我批准的用户画像增量（总管通过 `@PROFILE.md` 加载）；环境变量 `JARVIS_HOME` 可以把整套目录挪到别处。评测用例 `evals/cases/*.json` 由 `init` 拷进家目录，可以自己加。

## 限制

- **Codex worker 不经过门禁 hook。** Codex 没有 PreToolUse 钩子，只能靠它自己的沙箱：builder 固定为 `workspace-write`（只能写工作目录和临时目录，默认不联网），`--read-only` 时为 `read-only`。因此 Codex builder 做不了需要写缓存目录或联网的事（比如首次 `go build` 下载依赖），这类活交给 Claude builder。可选的 cursor-agent preset 同样没有门禁，且以 `--force` 运行，默认配置里没有启用。
- **G3 只能在终端批准。** Claude Code 会话里（包括 `!` 前缀和 weaverbird 拉起的会话）执行 `jarvis approve` 会被拒绝，手机上没法放行 G3。
- **门禁是正则匹配。** 它能挡住常见写法，挡不住刻意绕过（比如写进脚本再执行）；`CLAUDE.md` 要求总管不绕过，但这是约定，不是沙箱。
- **睡眠只读得到会话的一部分。** 每个会话压缩后截到 24K 字符，超长会话的中段会丢；汇总模型只看得到事实目录、看不到正文，所以只允许新增和追加，不允许改写。
- **成本是估算值。** 经 llm-relay 的非 Anthropic 模型按 Claude Code 自带价目估算；Codex 的成本记为 0，只有 tokens 可信。
- **skill 门禁只管 Jarvis 自己的代理。** 我自己的 Claude Code 会话不挂这个 hook，照常能改 skill。代理写成脚本再执行也能绕过（同上，是约定不是沙箱）。skill 任务的验收命令如果写成 `~/.claude/skills/...` 的绝对路径，验的是线上版本而不是 worktree 里的改动。
- **不要给写类 worker 用 `--bare`。** 实测 `--bare` 会连 `--settings` 注入的门禁 hook 一起跳过；jarvis 只在睡眠的纯文本整理（无工具）里用它。
- **检索是文件扫描**（英文分词 + 中文二元组 + TF-IDF），没有向量检索；记忆量到几千条以上时需要重新评估。
- 评测集目前只有 3 个用例，样本太少，结果只能看趋势。

## 排障

| 现象 | 原因 | 处理 |
|---|---|---|
| `jarvis: jarvis.json missing: run jarvis init` | 没初始化或 `JARVIS_HOME` 指错 | `jarvis init` |
| 提交报 `not a git repository` | 家目录是旧版本 `init` 建的，当时不做 `git init` | 再跑一次 `jarvis init`（只补缺的文件和 git 仓库） |
| `git commit: ... must include at least one 'Co-Authored-By'` | 全局 commit-msg 钩子要求 co-author，旧版本 jarvis 的提交没带 | 用当前版本重新 `go build`（提交会带 `Co-Authored-By: Jarvis <jarvis@noreply.local>`） |
| `jarvis sleep --dry-run` 显示 0 个会话 | 当天没有超过 20KB 的会话，或都已处理过（`state/processed.json`） | 换日期确认；降低 `sleep.min_bytes` |
| worker 报 `--preset is required` 或 401 | preset 名写错，或 llm-relay 没起 | `llm-relay presets`、`llm-relay status` |
| verify 报 `same as builder` | `--llm` 选了和 builder 同家族的 preset | claude 家族的 builder 用 `cxr` 或 `ccl` 验收 |
| 晨报没收到 | `brief.user_id` 为空（只存本地，看 `episodes/<date>/BRIEF.md`），或 lark-cli 登录过期 | `jarvis brief --dry-run` 看请求；`lark-cli auth status` |
