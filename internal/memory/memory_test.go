package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) string {
	t.Helper()
	t.Setenv("JARVIS_HOME", t.TempDir())
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("- [Old](feedback_old.md) — old hook\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "feedback_old.md"), []byte("---\nname: Old\ndescription: old hook\ntype: feedback\n---\nold body\n"), 0o644))
	return dir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAddUpdateRetireRevert(t *testing.T) {
	dir := setup(t)
	oldFact := read(t, filepath.Join(dir, "feedback_old.md"))
	entries, review, errs := Apply(dir, "2026-11-26", []Op{
		{Op: "add", Name: "feedback-block-level-edits", Type: "feedback", Title: "Block-level Feishu edits", Description: "edit Feishu docs block by block", Body: "Never overwrite.\n**Why:** lost edits twice.", Reason: "corrected"},
		{Op: "update", File: "feedback_old.md", Description: "new hook", Body: "new detail"},
		{Op: "add", Name: "Bad Name", Type: "feedback", Description: "x", Body: "y"},
		{Op: "update", File: "../../etc/passwd", Body: "x"},
		{Op: "retire", File: "feedback_old.md", Reason: "superseded"},
		{Op: "retire", File: "feedback_missing.md"},
	}, 5)
	if len(entries) != 2 || len(review) != 1 || len(errs) != 3 {
		t.Fatalf("entries=%d review=%d errs=%v", len(entries), len(review), errs)
	}
	idx := read(t, filepath.Join(dir, "MEMORY.md"))
	if !strings.Contains(idx, "- [Old](feedback_old.md) — old hook") || !strings.Contains(idx, "(feedback_block_level_edits.md) — edit Feishu docs block by block") {
		t.Fatalf("type prefix not stripped, or update touched the index:\n%s", idx)
	}
	fact := read(t, filepath.Join(dir, "feedback_block_level_edits.md"))
	if !strings.Contains(fact, "metadata:\n  type: feedback\n") || !strings.Contains(fact, "Never overwrite.") {
		t.Fatalf("fact:\n%s", fact)
	}
	// update only appends: the old text survives byte for byte.
	updated := read(t, filepath.Join(dir, "feedback_old.md"))
	if !strings.HasPrefix(updated, strings.TrimRight(oldFact, "\n")) || !strings.HasSuffix(updated, "<!-- jarvis-sleep 2026-11-26 -->\nnew detail\n") {
		t.Fatalf("update must append:\n%s", updated)
	}
	if _, err := os.Stat(filepath.Join(dir, "feedback_old.md")); err != nil {
		t.Fatal("retire must wait for approval")
	}

	must(t, Revert(dir, entries[1].ID))
	if read(t, filepath.Join(dir, "feedback_old.md")) != oldFact {
		t.Fatal("update not reverted byte-exact")
	}
	if err := Revert(dir, entries[1].ID); err == nil {
		t.Fatal("double revert must fail")
	}

	// A human edit after the op blocks the revert.
	must(t, os.WriteFile(filepath.Join(dir, "feedback_block_level_edits.md"), []byte("human edit"), 0o644))
	if err := Revert(dir, entries[0].ID); err == nil {
		t.Fatal("revert must refuse to clobber a later edit")
	}

	// The approved retire archives the file and drops its index line.
	retired, err := ApplyApproved(dir, "2026-11-26-01", review[0])
	must(t, err)
	if _, err := os.Stat(filepath.Join(dir, "feedback_old.md")); !os.IsNotExist(err) {
		t.Fatal("retired file still present")
	}
	if strings.Contains(read(t, filepath.Join(dir, "MEMORY.md")), "feedback_old.md") {
		t.Fatal("retired index line still present")
	}
	must(t, Revert(dir, retired.ID))
	if !strings.Contains(read(t, filepath.Join(dir, "MEMORY.md")), "(feedback_old.md)") || read(t, filepath.Join(dir, "feedback_old.md")) != oldFact {
		t.Fatal("retire revert did not restore fact and index")
	}
}

func TestApplyRespectsLimit(t *testing.T) {
	dir := setup(t)
	ops := []Op{
		{Op: "add", Name: "a-one", Type: "user", Description: "d", Body: "b"},
		{Op: "add", Name: "a-two", Type: "user", Description: "d", Body: "b"},
	}
	entries, _, errs := Apply(dir, "2026-11-26", ops, 1)
	if len(entries) != 1 || len(errs) != 1 {
		t.Fatalf("limit not enforced: %d %v", len(entries), errs)
	}
	again, _, _ := Apply(dir, "2026-11-26", ops[1:], 1)
	if len(again) != 1 || again[0].ID != "2026-11-26-02-add" {
		t.Fatalf("a re-run must not reuse journal ids: %+v", again)
	}
}

func TestSupersedeMarksOldFactAndRevertsCleanly(t *testing.T) {
	dir := setup(t)
	oldPath := filepath.Join(dir, "feedback_old.md")
	oldBefore := read(t, oldPath)
	op := Op{Op: "supersede", File: "feedback_old.md", Name: "new-way", Type: "feedback", Title: "New way",
		Description: "the new way", Body: "Do it the new way.", Reason: "user changed their mind"}
	entries, _, errs := Apply(dir, "2026-12-03", []Op{op}, 5)
	if len(errs) > 0 || len(entries) != 2 || entries[0].Op != "add" || entries[1].Op != "supersede" {
		t.Fatalf("supersede: %+v %v", entries, errs)
	}
	old := read(t, oldPath)
	idx := read(t, filepath.Join(dir, "MEMORY.md"))
	if !strings.Contains(old, "superseded_by: feedback_new_way.md") || !strings.Contains(old, "old body") {
		t.Fatalf("old fact keeps its text and gains superseded_by:\n%s", old)
	}
	if strings.Contains(idx, "feedback_old.md") || !strings.Contains(idx, "feedback_new_way.md") {
		t.Fatalf("index should drop the old fact and list the new one:\n%s", idx)
	}
	if _, _, errs := Apply(dir, "2026-12-04", []Op{op}, 5); len(errs) == 0 {
		t.Fatal("superseding a superseded fact must fail")
	}
	must(t, Revert(dir, entries[1].ID))
	if read(t, oldPath) != oldBefore || !strings.Contains(read(t, filepath.Join(dir, "MEMORY.md")), "feedback_old.md") {
		t.Fatal("revert restores the old fact and its index line")
	}
}
