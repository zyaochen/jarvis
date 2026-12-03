package schedule

import (
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestCronNextAndPrev(t *testing.T) {
	cases := []struct{ cron, from, next, prev string }{
		{"0 9 * * 1", "2026-12-02 10:00", "2026-12-07 09:00", "2026-11-30 09:00"}, // Wed → Mondays
		{"*/15 * * * *", "2026-12-02 10:07", "2026-12-02 10:15", "2026-12-02 10:00"},
		{"30 2 1 * *", "2026-12-02 10:00", "2027-01-01 02:30", "2026-12-01 02:30"},
		{"0 8-18/5 * * 1-5", "2026-12-04 18:30", "2026-12-07 08:00", "2026-12-04 18:00"}, // Fri → Mon
		{"0 12 * * 7", "2026-12-02 10:00", "2026-12-06 12:00", "2026-11-29 12:00"},       // 7 = Sunday
		{"0 0 13 * 5", "2026-12-02 10:00", "2026-12-04 00:00", "2026-11-27 00:00"},       // day-of-month OR Friday
	}
	for _, c := range cases {
		s, err := ParseSpec(c.cron, "")
		if err != nil {
			t.Fatalf("%s: %v", c.cron, err)
		}
		if got := s.Next(at(c.from)); !got.Equal(at(c.next)) {
			t.Errorf("%s next after %s = %s, want %s", c.cron, c.from, got, c.next)
		}
		if got := s.Prev(at(c.from)); !got.Equal(at(c.prev)) {
			t.Errorf("%s prev at %s = %s, want %s", c.cron, c.from, got, c.prev)
		}
	}
	for _, bad := range []string{"* * * *", "60 * * * *", "* 24 * * *", "*/0 * * * *", "a * * * *", "5-1 * * * *"} {
		if _, err := ParseSpec(bad, ""); err == nil {
			t.Errorf("%q should not parse", bad)
		}
	}
	if _, err := ParseSpec("", "30s"); err == nil {
		t.Error("sub-minute interval should be rejected")
	}
}

func TestAddValidatesAndDueWaitsForTheNextSlot(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	defer func(f func() time.Time) { home.Now = f }(home.Now)
	home.Now = func() time.Time { return at("2026-12-02 10:00") } // a Wednesday

	weekly, _ := ParseSpec("0 9 * * 1", "")
	if _, err := Add(Schedule{Name: "weekly", Spec: weekly, Prompt: "write the report"}); err == nil ||
		!strings.Contains(err.Error(), "--accept") {
		t.Fatalf("prompt schedule without accept: %v", err)
	}
	often, _ := ParseSpec("", "30m")
	if _, err := Add(Schedule{Name: "often", Spec: often, Prompt: "p", Accept: []string{"true"}}); err == nil {
		t.Fatal("a prompt schedule every 30m must be refused")
	}
	if _, err := Add(Schedule{Name: "ci", Spec: often, Check: "true"}); err != nil {
		t.Fatalf("a 30m check is fine: %v", err)
	}
	if _, err := Add(Schedule{Name: "weekly", Spec: weekly, Prompt: "write the report", Accept: []string{"test -s r.md"}}); err != nil {
		t.Fatal(err)
	}
	s, err := Get("weekly")
	if err != nil {
		t.Fatal(err)
	}
	if s.Due(State{}, at("2026-12-02 10:05")) {
		t.Fatal("Monday's slot passed before the schedule existed; it must not fire on Wednesday")
	}
	if !s.Due(State{}, at("2026-12-07 09:00")) {
		t.Fatal("next Monday 09:00 is due")
	}
	// The machine slept through two Mondays: one catch-up fire, not two.
	if !s.Due(State{LastFire: at("2026-12-07 09:00").Format(time.RFC3339)}, at("2026-12-22 08:00")) {
		t.Fatal("a missed slot should fire once on wake")
	}
	st := State{LastFire: at("2026-12-22 08:00").Format(time.RFC3339)}
	if s.Due(st, at("2026-12-22 08:15")) {
		t.Fatal("already fired for the latest slot")
	}
	if err := SetEnabled("weekly", false); err != nil {
		t.Fatal(err)
	}
	if s, _ = Get("weekly"); s.Due(State{}, at("2026-12-07 09:00")) {
		t.Fatal("a disabled schedule never fires")
	}
}
