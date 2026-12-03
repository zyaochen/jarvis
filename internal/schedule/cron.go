package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Spec is when a schedule fires: a 5-field cron expression in local time
// ("minute hour day-of-month month day-of-week") or a fixed interval.
type Spec struct {
	Cron  string
	Every time.Duration

	fields [5]map[int]bool
	domAny bool
	dowAny bool
}

var fieldRange = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// ParseSpec reads either cron (5 fields) or every (a Go duration like 30m).
func ParseSpec(cron, every string) (*Spec, error) {
	switch {
	case cron != "" && every != "":
		return nil, fmt.Errorf("set cron or every, not both")
	case every != "":
		d, err := time.ParseDuration(every)
		if err != nil {
			return nil, fmt.Errorf("every: %w", err)
		}
		if d < time.Minute {
			return nil, fmt.Errorf("every must be at least 1m, got %s", d)
		}
		return &Spec{Every: d}, nil
	case cron == "":
		return nil, fmt.Errorf("set cron or every")
	}
	parts := strings.Fields(cron)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron %q: want 5 fields (minute hour day month weekday)", cron)
	}
	s := &Spec{Cron: cron, domAny: parts[2] == "*", dowAny: parts[4] == "*"}
	for i, p := range parts {
		m, err := parseField(p, fieldRange[i][0], fieldRange[i][1], i == 4)
		if err != nil {
			return nil, fmt.Errorf("cron %q field %d: %w", cron, i+1, err)
		}
		s.fields[i] = m
	}
	return s, nil
}

func parseField(f string, lo, hi int, dow bool) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(f, ",") {
		step := 1
		if base, s, ok := strings.Cut(part, "/"); ok {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("bad step %q", s)
			}
			part, step = base, n
		}
		from, to := lo, hi
		switch {
		case part == "*":
		case strings.Contains(part, "-"):
			a, b, _ := strings.Cut(part, "-")
			var err1, err2 error
			from, err1 = strconv.Atoi(a)
			to, err2 = strconv.Atoi(b)
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("bad range %q", part)
			}
		default:
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("bad value %q", part)
			}
			from, to = n, n
			if step > 1 {
				to = hi
			}
		}
		if from < lo || to > hi || from > to {
			return nil, fmt.Errorf("%q out of range %d-%d", part, lo, hi)
		}
		for v := from; v <= to; v += step {
			out[v] = true
		}
	}
	if dow && out[7] {
		delete(out, 7)
		out[0] = true // 7 is Sunday too
	}
	return out, nil
}

func (s *Spec) dayMatches(t time.Time) bool {
	dom := s.fields[2][t.Day()]
	dow := s.fields[4][int(t.Weekday())]
	// Classic cron: when both day fields are restricted, either may match.
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dow
	case s.dowAny:
		return dom
	}
	return dom || dow
}

// Prev returns the latest fire time at or before t (zero if none in a year).
// For an interval spec it is t truncated to the interval since the epoch.
func (s *Spec) Prev(t time.Time) time.Time {
	if s.Every > 0 {
		return t.Truncate(s.Every)
	}
	t = t.Truncate(time.Minute)
	for limit := t.AddDate(-1, 0, 0); !t.Before(limit); {
		if !s.fields[3][int(t.Month())] || !s.dayMatches(t) {
			// Jump to the last minute of the previous day.
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()).Add(-time.Minute)
			continue
		}
		if !s.fields[1][t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location()).Add(-time.Minute)
			continue
		}
		if s.fields[0][t.Minute()] {
			return t
		}
		t = t.Add(-time.Minute)
	}
	return time.Time{}
}

// Next returns the first fire time strictly after t (zero if none in a year).
func (s *Spec) Next(t time.Time) time.Time {
	if s.Every > 0 {
		return t.Truncate(s.Every).Add(s.Every)
	}
	t = t.Truncate(time.Minute).Add(time.Minute)
	for limit := t.AddDate(1, 0, 0); t.Before(limit); {
		if !s.fields[3][int(t.Month())] || !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.fields[1][t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if s.fields[0][t.Minute()] {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}

// String is the spec as written.
func (s *Spec) String() string {
	if s.Every > 0 {
		return "every " + s.Every.String()
	}
	return s.Cron
}
