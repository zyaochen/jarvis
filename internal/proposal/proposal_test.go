package proposal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/memory"
)

func TestInsertUnder(t *testing.T) {
	doc := "# Profile\n\n## 沟通\n\n- 中文\n\n## 交付\n\n- 结论先行\n"
	got := insertUnder(doc, "## 沟通", "- 不复读问题\n")
	want := "# Profile\n\n## 沟通\n\n- 中文\n- 不复读问题\n\n## 交付\n\n- 结论先行\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	got = insertUnder(doc, "## 新节", "- x\n")
	if !strings.HasSuffix(got, "\n## 新节\n\n- x\n") {
		t.Fatalf("new section not appended:\n%s", got)
	}
}

func TestWriteApplyReject(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	ids, err := Write("2026-11-26", []Input{
		{Kind: Profile, Title: "prefers block-level edits", Section: "交付", Text: "飞书改文档只做 block 级编辑", Reason: "corrected twice", Evidence: []string{"ep1"}},
		{Kind: Skill, Title: "doc gate skill", Skill: "doc-gate", Text: "wrap doc_gate.py", Reason: "repeated 4x"},
		{Kind: Profile, Title: "token sk-ant-api03-AbCdEfGhIjKlMnOpQrStUv", Text: "x", Reason: "y"},
	})
	if err != nil || len(ids) != 3 {
		t.Fatalf("write: %v %v", ids, err)
	}
	pending, err := List("pending")
	if err != nil || len(pending) != 3 {
		t.Fatalf("list: %d %v", len(pending), err)
	}
	if strings.Contains(pending[2].Title, "AbCdEfGh") {
		t.Fatalf("title not redacted: %s", pending[2].Title)
	}
	if _, err := Apply(ids[0], ""); err != nil {
		t.Fatal(err)
	}
	profile, _ := os.ReadFile(home.Path("PROFILE.md"))
	if !strings.Contains(string(profile), "## 交付\n\n- 飞书改文档只做 block 级编辑") {
		t.Fatalf("profile not updated:\n%s", profile)
	}
	if _, err := Apply(ids[0], ""); err == nil {
		t.Fatal("applying twice must fail")
	}
	msg, err := Apply(ids[1], "")
	if err != nil || !strings.HasPrefix(msg, "created task ") {
		t.Fatalf("skill apply: %q %v", msg, err)
	}
	if err := Reject(ids[2], ""); err == nil {
		t.Fatal("reject without reason must fail")
	}
	if err := Reject(ids[2], "not a preference"); err != nil {
		t.Fatal(err)
	}
}

func TestFactProposalRetiresOnApproval(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	mem := t.TempDir()
	if err := os.WriteFile(filepath.Join(mem, "MEMORY.md"), []byte("- [Old](project_old.md) — old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mem, "project_old.md"), []byte("---\nname: old\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ids, err := Write("2026-11-26", []Input{{Kind: Fact, Title: "retire project_old.md", Text: "x", Reason: "done", Op: &memory.Op{Op: "retire", File: "project_old.md"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Write("2026-11-26", []Input{{Kind: Fact, Title: "no op"}}); err == nil {
		t.Fatal("a fact proposal without an op must be refused")
	}
	msg, err := Apply(ids[0], mem)
	if err != nil || !strings.Contains(msg, "retire project_old.md") {
		t.Fatalf("apply: %q %v", msg, err)
	}
	if _, err := os.Stat(filepath.Join(mem, "project_old.md")); !os.IsNotExist(err) {
		t.Fatal("fact not retired")
	}
}

func TestExpireOldPending(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	if _, err := Write("2026-11-01", []Input{{Kind: Profile, Title: "old", Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Write("2026-11-30", []Input{{Kind: Profile, Title: "new", Text: "y"}}); err != nil {
		t.Fatal(err)
	}
	ids, err := Expire(14, time.Date(2026, 12, 3, 2, 37, 0, 0, time.Local))
	if err != nil || len(ids) != 1 || ids[0] != "2026-11-01-01" {
		t.Fatalf("expire: %v %v", ids, err)
	}
	if left, _ := List("pending"); len(left) != 1 || left[0].Title != "new" {
		t.Fatalf("pending after expiry: %+v", left)
	}
}
