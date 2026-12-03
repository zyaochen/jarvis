// Package gitx makes the small, path-scoped commits Jarvis records its own
// changes with, so every nightly change is reviewable and revertible.
package gitx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Trailer marks commits made by Jarvis itself (and satisfies commit-msg hooks
// that require a co-author).
const Trailer = "Co-Authored-By: Jarvis <jarvis@noreply.local>"

func git(repo string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// Run runs git in repo and returns its trimmed combined output.
func Run(repo string, args ...string) (string, error) { return git(repo, args...) }

// Commit stages and commits only the given paths (relative to repo; missing
// and git-ignored ones are skipped). No change = no commit.
func Commit(repo string, paths []string, msg string) (bool, error) {
	var present []string
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(repo, p)); err != nil {
			continue
		}
		if _, err := git(repo, "check-ignore", "-q", "--", p); err == nil {
			continue
		}
		present = append(present, p)
	}
	paths = present
	if len(paths) == 0 {
		return false, nil
	}
	if out, err := git(repo, append([]string{"add", "--all", "--"}, paths...)...); err != nil {
		return false, fmt.Errorf("git add: %v: %s", err, out)
	}
	_, err := git(repo, append([]string{"diff", "--cached", "--quiet", "--"}, paths...)...)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return false, nil
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		return false, fmt.Errorf("git diff: %w", err)
	}
	if out, err := git(repo, append([]string{"commit", "-q", "-m", msg + "\n\n" + Trailer, "--"}, paths...)...); err != nil {
		return false, fmt.Errorf("git commit: %v: %s", err, out)
	}
	return true, nil
}
