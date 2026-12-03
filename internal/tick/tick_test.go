package tick

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/schedule"
	"github.com/zyaochen/jarvis/internal/task"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

type fakes struct {
	dispatched []string
	presets    []string
	notices    []string
}

func (f *fakes) deps() Deps {
	return Deps{
		Dispatch: func(id, why, preset string) error {
			f.dispatched = append(f.dispatched, id)
			f.presets = append(f.presets, preset)
			return nil
		},
		Notify: func(_ context.Context, key, text string) (bool, error) {
			f.notices = append(f.notices, text)
			return true, nil
		},
	}
}

func setClock(t *testing.T, now *time.Time) {
	old := home.Now
	home.Now = func() time.Time { return *now }
	t.Cleanup(func() { home.Now = old })
}

func TestTickFiresSchedulesAndSpeaksOnlyOnChange(t *testing.T) {
	jhome := t.TempDir()
	t.Setenv("JARVIS_HOME", jhome)
	now := at("2026-12-07 08:00") // Monday
	setClock(t, &now)
	cfg := home.Default()
	ctx := context.Background()

	daily, _ := schedule.ParseSpec("0 9 * * *", "")
	if _, err := schedule.Add(schedule.Schedule{Name: "daily", Title: "Daily digest", Spec: daily, Prompt: "write digest.md", Accept: []string{"test -s digest.md"}}); err != nil {
		t.Fatal(err)
	}
	every, _ := schedule.ParseSpec("", "30m")
	if _, err := schedule.Add(schedule.Schedule{Name: "ci", Spec: every, Check: "test ! -f " + filepath.Join(jhome, "broken"), Prompt: "fix the build"}); err != nil {
		t.Fatal(err)
	}
	f := &fakes{}

	now = at("2026-12-07 09:30")
	res, err := Run(ctx, cfg, now, false, f.deps())
	if err != nil {
		t.Fatal(err)
	}
	if len(f.dispatched) != 1 || f.presets[0] != cfg.Tick.Preset || len(f.notices) != 0 {
		t.Fatalf("09:30: want one dispatch (daily) and silence, got %+v %+v", f, res)
	}
	tk, err := task.Load(f.dispatched[0])
	if err != nil || tk.Source() != "schedule/daily" || tk.Accept()[0] != "test -s digest.md" {
		t.Fatalf("scheduled task contract: %+v %v", tk, err)
	}

	// The check starts failing: one notice, and the failure goes to a director
	// with the check itself as the acceptance command.
	if err := os.WriteFile(filepath.Join(jhome, "broken"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	now = at("2026-12-07 10:00")
	if _, err := Run(ctx, cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatched) != 2 || len(f.notices) != 1 || !strings.Contains(f.notices[0], "检查 ci 失败") || !strings.Contains(f.notices[0], f.dispatched[1]) {
		t.Fatalf("10:00: %+v", f)
	}
	fix, _ := task.Load(f.dispatched[1])
	if !strings.Contains(fix.Accept()[0], "test ! -f") || !strings.Contains(fix.Doc.Body, "exit 1") {
		t.Fatalf("fix task should carry the check output and accept on it: %+v", fix.Doc)
	}

	// Still failing, nothing new: no second notice, no second dispatch.
	now = at("2026-12-07 10:30")
	if _, err := Run(ctx, cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatched) != 2 || len(f.notices) != 1 {
		t.Fatalf("10:30 must stay quiet: %+v", f)
	}

	// A task parks for the human: one notice naming it.
	if _, err := task.SetState(f.dispatched[0], task.AwaitingHuman, "director", "needs push approval"); err != nil {
		t.Fatal(err)
	}
	now = at("2026-12-07 10:45")
	if _, err := Run(ctx, cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.notices) != 2 || !strings.Contains(f.notices[1], "等你决定") || !strings.Contains(f.notices[1], "needs push approval") {
		t.Fatalf("10:45: %+v", f.notices)
	}
}

func TestQuietHoursHoldNoticesAndDropOnesNoLongerTrue(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	now := at("2026-12-07 23:30")
	setClock(t, &now)
	cfg := home.Default() // active 08:00-23:00
	a, _ := task.New(task.NewOpts{Title: "A", Goal: "g"})
	b, _ := task.New(task.NewOpts{Title: "B", Goal: "g"})
	for _, tk := range []*task.Task{a, b} {
		if _, err := task.SetState(tk.ID, task.AwaitingHuman, "director", "decide "+tk.Title()); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakes{}
	res, err := Run(context.Background(), cfg, now, false, f.deps())
	if err != nil || !res.Quiet || len(f.notices) != 0 || len(res.New) != 2 {
		t.Fatalf("23:30 should queue silently: %+v %v %+v", res, err, f)
	}
	// The human answers A overnight; only B is still worth saying at 08:00.
	if _, err := task.SetState(a.ID, task.Running, "human", ""); err != nil {
		t.Fatal(err)
	}
	now = at("2026-12-08 08:05")
	if _, err := Run(context.Background(), cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.notices) != 1 || strings.Contains(f.notices[0], "decide A") || !strings.Contains(f.notices[0], "decide B") {
		t.Fatalf("08:05: %q", f.notices)
	}
}

func TestDispatchRespectsParallelLimitAndRetries(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	now := at("2026-12-07 08:00")
	setClock(t, &now)
	cfg := home.Default()
	cfg.Tick.MaxParallel = 1
	spec, _ := schedule.ParseSpec("0 9 * * *", "")
	if _, err := schedule.Add(schedule.Schedule{Name: "daily", Spec: spec, Prompt: "p", Accept: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	// A live director (this test process) occupies the only slot.
	if err := home.WriteFile(filepath.Join(PidDir(), "other.pid"), []byte(fmt.Sprint(os.Getpid()))); err != nil {
		t.Fatal(err)
	}
	f := &fakes{}
	now = at("2026-12-07 09:10")
	if _, err := Run(context.Background(), cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatched) != 0 || len(f.notices) != 1 || !strings.Contains(f.notices[0], "没派出去") {
		t.Fatalf("slot busy: %+v", f)
	}
	if err := os.Remove(filepath.Join(PidDir(), "other.pid")); err != nil {
		t.Fatal(err)
	}
	now = at("2026-12-07 09:25")
	if _, err := Run(context.Background(), cfg, now, false, f.deps()); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatched) != 1 {
		t.Fatalf("the skipped slot should be retried once the slot frees: %+v", f)
	}
}

func TestActiveHours(t *testing.T) {
	for _, c := range []struct {
		window, now string
		want        bool
	}{
		{"08:00-23:00", "2026-12-07 07:59", false},
		{"08:00-23:00", "2026-12-07 08:00", true},
		{"08:00-23:00", "2026-12-07 23:00", false},
		{"22:00-07:00", "2026-12-07 23:30", true},
		{"22:00-07:00", "2026-12-07 12:00", false},
		{"", "2026-12-07 03:00", true},
	} {
		if got := Active(c.window, at(c.now)); got != c.want {
			t.Errorf("Active(%q, %s) = %v", c.window, c.now, got)
		}
	}
}
