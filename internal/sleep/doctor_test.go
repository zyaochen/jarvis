package sleep

import (
	"strings"
	"testing"
)

func TestAuditReport(t *testing.T) {
	mk := func(name string, score int, rules ...string) auditSkill {
		s := auditSkill{Name: name, Score: score}
		for _, r := range rules {
			s.Findings = append(s.Findings, struct {
				Rule     string `json:"rule"`
				Severity string `json:"severity"`
				Message  string `json:"message"`
			}{r, "warn", r + " msg"})
		}
		return s
	}
	prev := map[string]auditSkill{"a": mk("a", 90, "size"), "b": mk("b", 80), "c": mk("c", 95, "size")}
	cur := []auditSkill{mk("a", 90, "size"), mk("b", 65, "links"), mk("c", 95, "size", "desc"), mk("d", 60, "x"), mk("e", 99, "y")}
	got := auditReport(cur, prev)
	for _, want := range []string{"- b: score 80 → 65; score 65 < 70; warn links", "- c: warn desc", "- d: score 60 < 70; warn x"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "- a:") || strings.Contains(got, "- e:") {
		t.Errorf("unchanged or healthy new skills must not be reported:\n%s", got)
	}
	if again := auditReport(cur, snapshot(cur)); again != "" {
		t.Fatalf("an unchanged audit must not be reported twice:\n%s", again)
	}
	if auditReport(cur[:1], prev) != "" {
		t.Error("nothing new must give an empty report")
	}
}

func TestCandidateLineReadsTheTable(t *testing.T) {
	report := "## Top Candidates\n\n| # | signature | sessions | count |\n|---|---|---|---|\n| 1 | work / txt / spec | 177 | 177 |\n| 2 | source / run | 149 | 149 |\n"
	if got := candidateLine(report); got != "2 个候选，最多的是「work / txt / spec」（177 个会话）" {
		t.Fatalf("got %q", got)
	}
	if got := candidateLine("# nothing\n"); got != "没有候选" {
		t.Fatalf("got %q", got)
	}
}

func snapshot(skills []auditSkill) map[string]auditSkill {
	m := map[string]auditSkill{}
	for _, s := range skills {
		m[s.Name] = s
	}
	return m
}
