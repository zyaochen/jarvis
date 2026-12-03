// Package tick is what runs every few minutes: fire due schedules, look at
// the ledger for things the human should hear about, and send one short
// notice when something changed. Checks are shell commands and file reads;
// no model is called unless a schedule hands work to the director.
package tick

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/schedule"
	"github.com/zyaochen/jarvis/internal/task"
	"github.com/zyaochen/jarvis/internal/verify"
)

// Event is one thing worth telling the human. Durable events are derived
// from the ledger each tick and dropped if they stop being true before
// delivery; others (check transitions, skipped dispatches) are one-off.
type Event struct {
	Key     string `json:"key"`
	Text    string `json:"text"`
	At      string `json:"at"`
	Durable bool   `json:"durable,omitempty"`
}

// Deps are the side effects, replaceable in tests.
type Deps struct {
	// Dispatch starts a headless director on a task in the background.
	Dispatch func(taskID, why, preset string) error
	// Notify delivers one message; sent=false means it was only logged.
	Notify func(ctx context.Context, key, text string) (sent bool, err error)
}

// Result is what one tick did.
type Result struct {
	Fired     []string `json:"fired"`
	Started   []string `json:"started"` // task ids handed to a director
	New       []Event  `json:"new"`
	Delivered int      `json:"delivered"`
	Sent      bool     `json:"sent"`
	Quiet     bool     `json:"quiet,omitempty"` // outside active hours; notices wait
	Problems  []string `json:"problems,omitempty"`
}

type memo struct {
	Seen  map[string]string `json:"seen"`
	Queue []Event           `json:"queue"`
}

func memoPath() string { return home.Path("state", "heartbeat.json") }

// Run performs one tick at now. dry lists what is due and what would be
// said, without running checks, starting directors or sending.
func Run(ctx context.Context, cfg home.Config, now time.Time, dry bool, d Deps) (*Result, error) {
	unlock, err := lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	res := &Result{}
	var oneOff []Event
	if err := fire(ctx, cfg, now, dry, d, res, &oneOff); err != nil {
		res.Problems = append(res.Problems, err.Error())
	}
	durable, err := Collect(cfg, now)
	if err != nil {
		res.Problems = append(res.Problems, err.Error())
	}
	m, err := loadMemo()
	if err != nil {
		return res, err
	}
	res.New = m.enqueue(append(oneOff, durable...))
	m.revalidate(durable)
	if dry {
		for _, e := range m.Queue {
			fmt.Printf("would notify: %s\n", e.Text)
		}
		return res, nil
	}
	if !Active(cfg.Tick.ActiveHours, now) {
		res.Quiet = true
		return res, home.WriteJSON(memoPath(), m)
	}
	if len(m.Queue) > 0 {
		sent, err := d.Notify(ctx, "tick-"+now.Format("20060102-1504"), Compose(m.Queue))
		if err != nil {
			res.Problems = append(res.Problems, "notify: "+err.Error())
		} else {
			res.Delivered, res.Sent = len(m.Queue), sent
			for _, e := range m.Queue {
				m.Seen[e.Key] = home.Stamp()
			}
			m.Queue = nil
		}
	}
	m.prune(now)
	return res, home.WriteJSON(memoPath(), m)
}

func lock() (func(), error) {
	path := home.Path("state", "tick.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another tick is running")
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck // closing releases it anyway
		f.Close()
	}, nil
}

func fire(ctx context.Context, cfg home.Config, now time.Time, dry bool, d Deps, res *Result, out *[]Event) error {
	all, listErr := schedule.List()
	states, err := schedule.LoadState()
	if err != nil {
		return err
	}
	for _, s := range all {
		st := states[s.Name]
		if !s.Due(st, now) {
			continue
		}
		res.Fired = append(res.Fired, s.Name)
		if !dry {
			states[s.Name] = fireOne(ctx, cfg, s, st, now, d, res, out)
		}
	}
	if dry {
		return listErr
	}
	return errors.Join(listErr, schedule.UpdateState(func(m map[string]schedule.State) {
		for k, v := range states {
			m[k] = v
		}
	}))
}

// FireNow fires one schedule immediately, due or not (`jarvis schedule run`).
func FireNow(ctx context.Context, cfg home.Config, name string, now time.Time, d Deps) (*Result, []Event, error) {
	unlock, err := lock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	s, err := schedule.Get(name)
	if err != nil {
		return nil, nil, err
	}
	states, err := schedule.LoadState()
	if err != nil {
		return nil, nil, err
	}
	res := &Result{Fired: []string{name}}
	var evs []Event
	st := fireOne(ctx, cfg, s, states[name], now, d, res, &evs)
	return res, evs, schedule.UpdateState(func(m map[string]schedule.State) { m[name] = st })
}

func fireOne(ctx context.Context, cfg home.Config, s *schedule.Schedule, st schedule.State, now time.Time, d Deps, res *Result, out *[]Event) schedule.State {
	if s.Check != "" {
		st = check(ctx, cfg, s, st, now, d, res, out)
	} else if id, why := dispatch(cfg, s, "", now, d); id != "" {
		st.LastTask, st.LastNote = id, "started"
		res.Started = append(res.Started, id)
	} else {
		// Not started (budget, parallel limit): stay due and retry next tick,
		// but tell the human once per day.
		*out = append(*out, Event{Key: "skip:" + s.Name + ":" + now.Format("2006-01-02"), At: home.Stamp(),
			Text: fmt.Sprintf("定时任务 %s 到点了但没派出去：%s", s.Name, why)})
		st.LastNote = why
		return st
	}
	st.LastFire = now.Format(time.RFC3339)
	st.Fires++
	return st
}

// check runs a check schedule. Only a change of state is news: healthy →
// failing (and the first failing run) and failing → healthy. A failing
// check with a prompt also hands the problem to the director.
func check(ctx context.Context, cfg home.Config, s *schedule.Schedule, st schedule.State, now time.Time, d Deps, res *Result, out *[]Event) schedule.State {
	dir := home.Dir()
	if s.Workdir != "" {
		dir = home.Expand(s.Workdir)
	}
	r := verify.Commands(ctx, dir, []string{s.Check}, 5*time.Minute)[0]
	prev := st.LastExit
	st.LastExit = &r.Exit
	changed := (prev == nil && r.Exit != 0) || (prev != nil && (*prev == 0) != (r.Exit == 0))
	if !changed {
		return st
	}
	key := fmt.Sprintf("check:%s:%s", s.Name, now.Format(time.RFC3339))
	if r.Exit == 0 {
		*out = append(*out, Event{Key: key, At: home.Stamp(), Text: fmt.Sprintf("检查 %s 恢复正常", s.Name)})
		return st
	}
	text := fmt.Sprintf("检查 %s 失败（exit %d）：%s", s.Name, r.Exit, oneLine(r.Tail, 160))
	if s.Prompt != "" {
		extra := fmt.Sprintf("检查命令 `%s` 在 %s 失败，exit %d，输出末尾：\n```\n%s\n```", s.Check, dir, r.Exit, r.Tail)
		if id, why := dispatch(cfg, s, extra, now, d); id != "" {
			st.LastTask = id
			res.Started = append(res.Started, id)
			text += "；已派给总管：`" + id + "`"
		} else {
			text += "；没派给总管：" + why
		}
	}
	*out = append(*out, Event{Key: key, At: home.Stamp(), Text: text})
	return st
}

// dispatch opens the schedule's task and starts a director on it. It returns
// the task id, or "" and why it did not start.
func dispatch(cfg home.Config, s *schedule.Schedule, extra string, now time.Time, d Deps) (string, string) {
	if n := len(Running()); n >= max(1, cfg.Tick.MaxParallel) {
		return "", fmt.Sprintf("已有 %d 个总管在跑（tick.max_parallel=%d）", n, cfg.Tick.MaxParallel)
	}
	if spent := SpentToday(now); spent >= cfg.Tick.DailyBudgetUSD {
		return "", fmt.Sprintf("今天定时任务已花 $%.2f，达到 tick.daily_budget_usd=$%.2f", spent, cfg.Tick.DailyBudgetUSD)
	}
	accept := s.Accept
	if len(accept) == 0 && s.Check != "" {
		accept = []string{s.Check} // fixed means the check passes again
	}
	goal := s.Prompt
	if extra != "" {
		goal += "\n\n" + extra
	}
	t, err := task.New(task.NewOpts{
		Slug: s.Name, Title: s.Title + " · " + now.Format("2006-01-02"), Goal: goal,
		Kind: s.Kind, Gate: s.Gate, Workdir: s.Workdir, Accept: accept, Source: "schedule/" + s.Name,
		Boundaries: "定时任务，用户不在线：只在工作目录内工作；G3 一律挂起等用户放行。",
	})
	if err != nil {
		return "", "建任务失败：" + err.Error()
	}
	preset := s.Preset
	if preset == "" {
		preset = cfg.Tick.Preset
	}
	if err := d.Dispatch(t.ID, "这是定时任务「"+s.Name+"」自动发起的", preset); err != nil {
		if _, serr := task.SetState(t.ID, task.AwaitingHuman, "tick", "dispatch failed: "+err.Error()); serr != nil {
			return "", "启动总管失败：" + errors.Join(err, serr).Error()
		}
		return "", "启动总管失败：" + err.Error()
	}
	return t.ID, ""
}

// SpentToday sums worker cost on schedule-opened tasks for now's date.
func SpentToday(now time.Time) float64 {
	tasks, _ := task.List() // broken task dirs are reported by Collect
	day := now.Format("2006-01-02")
	total := 0.0
	for _, t := range tasks {
		if !strings.HasPrefix(t.Source(), "schedule/") {
			continue
		}
		for _, r := range t.Status.Runs {
			if strings.HasPrefix(r.At, day) {
				total += r.CostUSD
			}
		}
	}
	return total
}

// Collect derives the durable events from the ledger: tasks waiting for the
// human, scheduled tasks that ended, tasks gone quiet, a missed sleep.
func Collect(cfg home.Config, now time.Time) ([]Event, error) {
	tasks, err := task.List()
	running := map[string]bool{}
	for _, id := range Running() {
		running[id] = true
	}
	var out []Event
	add := func(key, text string) {
		out = append(out, Event{Key: key, Text: text, At: home.Stamp(), Durable: true})
	}
	for _, t := range tasks {
		if task.IsEval(t.ID) {
			continue
		}
		updated, _ := time.Parse(time.RFC3339, t.Status.Updated)
		switch {
		case t.Status.State == task.AwaitingHuman:
			note := ""
			if n := len(t.Status.Notes); n > 0 {
				note = " — " + oneLine(t.Status.Notes[n-1].Text, 140)
			}
			add(fmt.Sprintf("await:%s:%d", t.ID, len(t.Status.Notes)), fmt.Sprintf("等你决定：`%s` %s%s", t.ID, t.Title(), note))
		case !t.IsOpen() && strings.HasPrefix(t.Source(), "schedule/") && now.Sub(updated) < 7*24*time.Hour:
			add("end:"+t.ID, fmt.Sprintf("定时任务结束 [%s]：`%s` %s", t.Status.State, t.ID, oneLine(t.Status.Summary, 160)))
		case t.IsOpen() && !running[t.ID] && cfg.Tick.StaleHours > 0 && !updated.IsZero() &&
			now.Sub(updated) > time.Duration(cfg.Tick.StaleHours)*time.Hour:
			add("stale:"+t.ID+":"+t.Status.Updated, fmt.Sprintf("`%s` %s 已 %.0f 小时没有进展（%s）", t.ID, t.Title(), now.Sub(updated).Hours(), t.Status.State))
		}
	}
	if missed := missedSleep(now); missed != "" {
		add("sleep:"+missed, fmt.Sprintf("%s 的睡眠整理没有跑（查看 state/logs/sleep.log）", missed))
	}
	return out, err
}

// missedSleep names yesterday when its night left no report after 08:00,
// but only once the sleep has run at least once (a fresh home is not late).
func missedSleep(now time.Time) string {
	if now.Hour() < 8 {
		return ""
	}
	nights, err := filepath.Glob(home.Path("state", "sleep", "*", "report.json"))
	if err != nil || len(nights) == 0 {
		return ""
	}
	day := now.AddDate(0, 0, -1).Format("2006-01-02")
	if _, err := os.Stat(home.Path("state", "sleep", day, "report.json")); err == nil {
		return ""
	}
	return day
}

// Running lists task ids with a live background director (state/dispatch/<id>.pid).
func Running() []string {
	files, _ := filepath.Glob(filepath.Join(PidDir(), "*.pid")) // pattern is static
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		var pid int
		if err == nil {
			_, err = fmt.Sscan(string(raw), &pid)
		}
		if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
			os.Remove(f) //nolint:errcheck // stale pid file; best effort
			continue
		}
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".pid"))
	}
	sort.Strings(out)
	return out
}

// PidDir holds one pid file per background director.
func PidDir() string { return home.Path("state", "dispatch") }

func loadMemo() (*memo, error) {
	m := &memo{Seen: map[string]string{}}
	raw, err := os.ReadFile(memoPath())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("%s: %w", memoPath(), err)
	}
	if m.Seen == nil {
		m.Seen = map[string]string{}
	}
	return m, nil
}

// enqueue adds events not delivered or queued before and returns them.
func (m *memo) enqueue(evs []Event) []Event {
	queued := map[string]bool{}
	for _, e := range m.Queue {
		queued[e.Key] = true
	}
	var fresh []Event
	for _, e := range evs {
		if m.Seen[e.Key] != "" || queued[e.Key] {
			continue
		}
		queued[e.Key] = true
		m.Queue = append(m.Queue, e)
		fresh = append(fresh, e)
	}
	return fresh
}

// revalidate drops queued durable events that are no longer true (the human
// already answered the task while notices were held for quiet hours).
func (m *memo) revalidate(current []Event) {
	live := map[string]bool{}
	for _, e := range current {
		live[e.Key] = true
	}
	kept := m.Queue[:0]
	for _, e := range m.Queue {
		if !e.Durable || live[e.Key] {
			kept = append(kept, e)
		}
	}
	m.Queue = kept
}

func (m *memo) prune(now time.Time) {
	for k, at := range m.Seen {
		if t, err := time.Parse(time.RFC3339, at); err == nil && now.Sub(t) > 60*24*time.Hour {
			delete(m.Seen, k)
		}
	}
}

// Compose renders queued events as one message.
func Compose(evs []Event) string {
	var b strings.Builder
	b.WriteString("**Jarvis 提醒**\n\n")
	for _, e := range evs {
		fmt.Fprintf(&b, "- %s\n", e.Text)
	}
	b.WriteString("\n详情：终端 `jarvis task show <id>`，或 `jarvis board`。\n")
	return b.String()
}

// Active reports whether now falls in "HH:MM-HH:MM" (wrapping past midnight
// allowed). An empty or unparseable window means always.
func Active(window string, now time.Time) bool {
	a, b, ok := strings.Cut(window, "-")
	if !ok {
		return true
	}
	from, err1 := time.Parse("15:04", strings.TrimSpace(a))
	to, err2 := time.Parse("15:04", strings.TrimSpace(b))
	if err1 != nil || err2 != nil {
		return true
	}
	m := now.Hour()*60 + now.Minute()
	f, t := from.Hour()*60+from.Minute(), to.Hour()*60+to.Minute()
	if f <= t {
		return m >= f && m < t
	}
	return m >= f || m < t
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
