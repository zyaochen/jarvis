package recall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
