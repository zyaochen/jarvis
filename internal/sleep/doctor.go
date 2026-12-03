package sleep

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
)

// doctorChars caps each report handed to consolidate.
const doctorChars = 6000

// skillsDoctor runs the weekly, report-only skill scans and returns one
// summary line per scan plus the report texts. Everything it writes stays
// under state/skills-doctor: the skills repos are never written to.
func skillsDoctor(ctx context.Context, date string) ([]string, []string) {
	var lines, texts []string
	for _, scan := range []func(context.Context, string) (string, string, error){workflowScan, auditScan} {
		line, text, err := scan(ctx, date)
		if err != nil {
			lines = append(lines, err.Error())
			continue
		}
		lines = append(lines, line)
		if text != "" {
			texts = append(texts, clipText(text, doctorChars))
		}
	}
	return lines, texts
}

func doctorDir(elem ...string) string {
	return home.Path(append([]string{"state", "skills-doctor"}, elem...)...)
}

// workflowScan mines repeated workflows with workflow-packager, its state
// redirected to Jarvis.
func workflowScan(ctx context.Context, _ string) (string, string, error) {
	dir, err := filepath.EvalSymlinks(home.Expand("~/.claude/skills/workflow-packager"))
	if err != nil {
		return "", "", fmt.Errorf("workflow-packager: not installed (%v)", err)
	}
	state := doctorDir("workflow-packager")
	cctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "python3", filepath.Join(dir, "scripts", "build_candidates.py"), "--days", "30", "--min", "3", "--top", "3")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "WORKFLOW_PACKAGER_STATE_DIR="+state)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("workflow-packager: FAILED %v: %s", err, lastLine(string(out)))
	}
	matches, _ := filepath.Glob(filepath.Join(state, "candidates", "*.md")) // constant pattern
	if len(matches) == 0 {
		return "workflow-packager: ran, no candidates file", "", nil
	}
	sort.Strings(matches)
	raw, err := os.ReadFile(matches[len(matches)-1])
	if err != nil {
		return "", "", fmt.Errorf("workflow-packager: %v", err)
	}
	return "workflow-packager: " + candidateLine(string(raw)) + "（" + matches[len(matches)-1] + "）", "### workflow-packager candidates\n\n" + string(raw), nil
}

var candidateRow = regexp.MustCompile(`(?m)^\| \d+ \| ([^|]+?) \| (\d+) \|`)

// candidateLine says what the candidates table found, so the brief is
// readable on a phone without opening the report.
func candidateLine(report string) string {
	rows := candidateRow.FindAllStringSubmatch(report, -1)
	if len(rows) == 0 {
		return "没有候选"
	}
	return fmt.Sprintf("%d 个候选，最多的是「%s」（%s 个会话）", len(rows), rows[0][1], rows[0][2])
}

type auditSkill struct {
	Name     string `json:"name"`
	Score    int    `json:"score"`
	Findings []struct {
		Rule     string `json:"rule"`
		Severity string `json:"severity"`
		Message  string `json:"message"`
	} `json:"findings"`
}

// auditScan snapshots `skillctl audit --json` (read-only) and reports what
// regressed since the previous snapshot, the way skill-refiner's weekly
// script does, without writing into the skills repo.
func auditScan(ctx context.Context, date string) (string, string, error) {
	dir, err := filepath.EvalSymlinks(home.Expand("~/.claude/skills/skill-refiner"))
	if err != nil {
		return "", "", fmt.Errorf("skillctl audit: not installed (%v)", err)
	}
	root := dir
	for ; root != "/"; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "skills.config.json")); err == nil {
			break
		}
	}
	if root == "/" {
		return "", "", fmt.Errorf("skillctl audit: skills.config.json not found above %s", dir)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, filepath.Join(root, "skillctl"), "audit", "--json")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("skillctl audit: skillctl audit failed: %v", err)
	}
	var cur struct{ Skills []auditSkill }
	if err := json.Unmarshal(raw, &cur); err != nil {
		return "", "", fmt.Errorf("skillctl audit: audit output: %v", err)
	}
	snapDir := doctorDir("audit")
	prev := previousAudit(snapDir, date)
	path := filepath.Join(snapDir, date+".json")
	if err := home.WriteFile(path, raw); err != nil {
		return "", "", err
	}
	report := auditReport(cur.Skills, prev)
	if report == "" {
		return fmt.Sprintf("skillctl audit: %d 个 skill，没有新问题（%s）", len(cur.Skills), path), "", nil
	}
	return fmt.Sprintf("skillctl audit: %d 个 skill，%d 个有新问题（%s）", len(cur.Skills), strings.Count(report, "\n- ")+1, path), "### skillctl audit\n\n" + report, nil
}

func previousAudit(dir, date string) map[string]auditSkill {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json")) // constant pattern
	sort.Strings(files)
	prev := map[string]auditSkill{}
	for i := len(files) - 1; i >= 0; i-- {
		if filepath.Base(files[i]) == date+".json" {
			continue
		}
		raw, err := os.ReadFile(files[i])
		if err != nil {
			return prev
		}
		var p struct{ Skills []auditSkill }
		if json.Unmarshal(raw, &p) == nil {
			for _, s := range p.Skills {
				prev[s.Name] = s
			}
		}
		return prev
	}
	return prev
}

// auditReport lists score drops of 10+, skills newly under 70 and rules
// that newly fail or warn. Empty when there is nothing to act on.
func auditReport(cur []auditSkill, prev map[string]auditSkill) string {
	var b strings.Builder
	for _, s := range cur {
		var issues []string
		p, seen := prev[s.Name]
		if seen && s.Score-p.Score <= -10 {
			issues = append(issues, fmt.Sprintf("score %d → %d", p.Score, s.Score))
		}
		if s.Score < 70 && (!seen || s.Score != p.Score) { // unchanged low scores were reported already
			issues = append(issues, fmt.Sprintf("score %d < 70", s.Score))
		}
		old := map[string]bool{}
		for _, f := range p.Findings {
			old[f.Rule] = true
		}
		for _, f := range s.Findings {
			if (f.Severity == "fail" || f.Severity == "warn") && (!seen || !old[f.Rule]) && (seen || s.Score < 70) {
				issues = append(issues, f.Severity+" "+f.Rule+": "+f.Message)
			}
		}
		if len(issues) > 0 {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, strings.Join(issues, "; "))
		}
	}
	return b.String()
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "\n…(clipped)"
}
