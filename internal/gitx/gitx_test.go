package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCommitSkipsIgnoredPaths(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	repo := t.TempDir()
	if out, err := Run(repo, "init", "-q"); err != nil {
		t.Fatal(out)
	}
	for name, body := range map[string]string{".gitignore": "/tasks/\n", "tasks/a.md": "x", "notes.md": "y"} {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ok, err := Commit(repo, []string{"tasks/a.md", "notes.md"}, "m")
	if err != nil || !ok {
		t.Fatalf("commit with an ignored path: %v %v", ok, err)
	}
	if out, _ := Run(repo, "ls-files"); out != "notes.md" {
		t.Fatalf("tracked %q, want only notes.md", out)
	}
	if ok, err := Commit(repo, []string{"tasks/a.md"}, "m"); err != nil || ok {
		t.Fatalf("only ignored paths must be a no-op: %v %v", ok, err)
	}
}
