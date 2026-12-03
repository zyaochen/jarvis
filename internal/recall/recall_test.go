package recall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
)

func TestTermsMixesWordsAndCJKBigrams(t *testing.T) {
	got := Terms("Storage DR 冗余策略 llm-relay")
	for _, want := range []string{"storage", "dr", "冗余", "余策", "策略", "llm-relay"} {
		if got[want] == 0 {
			t.Errorf("missing term %q in %v", want, got)
		}
	}
}

func TestSearchRanksTitleAndCoverage(t *testing.T) {
	h := t.TempDir()
	t.Setenv("JARVIS_HOME", h)
	mem := filepath.Join(h, "mem")
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(mem, "feedback_term.md"), "---\nname: storage-term\ndescription: 存储容量的余量叫冗余\n---\n存储容量 UI 写冗余，不写留裕。\n")
	write(filepath.Join(mem, "project_relay.md"), "---\nname: relay\ndescription: llm-relay hosts gateways\n---\nnever kickstart -k\n")
	write(filepath.Join(mem, "MEMORY.md"), "- index mentions 冗余 too\n")
	write(filepath.Join(h, "episodes", "2026-11-25", "a.md"), "---\ntitle: 写分享稿\n---\n讨论了冗余与留裕的用词\n")
	write(filepath.Join(h, "tasks", "eval-20261125-1000-term", "PLAN.md"), "# 冗余 冗余 存储 的评测答案\n")
	cfg := home.Default()
	cfg.MemoryDir = mem

	hits, err := Search(cfg, "存储 冗余", "", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 || hits[0].Path != filepath.Join(mem, "feedback_term.md") {
		t.Fatalf("want the fact first, got %+v", hits)
	}
	for _, hit := range hits {
		if strings.Contains(hit.Path, "eval-") {
			t.Errorf("eval tasks must not be recalled: %+v", hit)
		}
		if filepath.Base(hit.Path) == "MEMORY.md" {
			t.Errorf("MEMORY.md index must not be searched: %+v", hit)
		}
	}
	only, err := Search(cfg, "冗余", "episode", 5)
	if err != nil || len(only) != 1 || only[0].Kind != "episode" {
		t.Fatalf("kind filter: %+v %v", only, err)
	}
}

func TestRankingDecaySupersedeAndCollapse(t *testing.T) {
	h := t.TempDir()
	t.Setenv("JARVIS_HOME", h)
	mem := filepath.Join(h, "mem")
	write := func(p, s string, age time.Duration) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	write(filepath.Join(h, "episodes", "2026-06-01", "old.md"), "---\ntitle: 发布流程\n---\n发布 npm 包的流程\n", 180*day)
	write(filepath.Join(h, "episodes", "2026-12-01", "new.md"), "---\ntitle: 发布流程\n---\n发布 npm 包的步骤\n", day)
	write(filepath.Join(mem, "feedback_release_old.md"), "---\nname: release-old\ndescription: 发布 npm 用 tag\nmetadata:\n  superseded_by: feedback_release_new.md\n---\n发布 npm 先打 tag 发布\n", 0)
	write(filepath.Join(mem, "feedback_release_new.md"), "---\nname: release-new\ndescription: 发布 npm 走 CI\n---\n发布 npm 由 CI 发布\n", 0)
	write(filepath.Join(h, "tasks", "20261201-pub", "TASK.md"), "---\ntitle: 发布 npm\n---\n发布 npm 包\n", day)
	write(filepath.Join(h, "tasks", "20261201-pub", "PLAN.md"), "# 发布 npm 计划\n发布 npm 包\n", day)
	cfg := home.Default()
	cfg.MemoryDir = mem

	eps, err := Search(cfg, "发布 npm", "episode", 5)
	if err != nil || len(eps) != 2 || !strings.HasSuffix(eps[0].Path, "new.md") {
		t.Fatalf("recent episode should rank first: %+v %v", eps, err)
	}
	facts, _ := Search(cfg, "发布 npm", "fact", 5)
	if len(facts) != 2 || !strings.HasSuffix(facts[0].Path, "new.md") || facts[1].Superseded != "feedback_release_new.md" {
		t.Fatalf("the superseding fact wins and the old one is marked: %+v", facts)
	}
	tasks, _ := Search(cfg, "发布 npm", "task", 5)
	if len(tasks) != 1 {
		t.Fatalf("TASK.md and PLAN.md of one task collapse into one hit: %+v", tasks)
	}

	if err := Record("发布 npm", facts); err != nil {
		t.Fatal(err)
	}
	if err := Record("npm", facts[:1]); err != nil {
		t.Fatal(err)
	}
	use, since, err := Usage()
	if err != nil || since == "" || use[facts[0].Path].Count != 2 || use[facts[1].Path].Count != 1 {
		t.Fatalf("usage: %+v %q %v", use, since, err)
	}
}
