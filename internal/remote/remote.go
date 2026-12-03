// Package remote runs a worker on another machine over SSH: the workdir is
// rsynced up before the run and back after it, and the worker process (and
// its token-heavy tool calls) runs there. The host needs llm-relay with the
// same presets, the clients, and jarvis on PATH for the gate hook.
package remote

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path"
	"strings"

	"github.com/zyaochen/jarvis/internal/home"
)

// Dir is where a task's workdir lives on the host.
func Dir(h home.Host, taskID string) string { return path.Join(h.Root, taskID, "work") }

// sshArgs are the options for every ssh call: no prompts, fail fast.
func sshArgs(h home.Host) []string {
	return []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", h.SSH}
}

// Command wraps argv so it runs in dir on the host, prompt on stdin.
func Command(h home.Host, dir string, env []string, argv []string) []string {
	var b strings.Builder
	fmt.Fprintf(&b, "cd %s && exec env", QuotePath(dir))
	for _, e := range env {
		b.WriteString(" " + Quote(e))
	}
	for _, a := range argv {
		b.WriteString(" " + Quote(a))
	}
	return append(append([]string{"ssh"}, sshArgs(h)...), b.String())
}

// Quote makes s one word for a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// QuotePath is Quote that keeps a leading ~/ meaning the remote home.
func QuotePath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return `"$HOME"/` + Quote(rest)
	}
	return Quote(p)
}

// Push mirrors the local workdir to the host and returns the remote dir.
func Push(ctx context.Context, h home.Host, taskID, local string) (string, error) {
	dir := Dir(h, taskID)
	if err := ssh(ctx, h, "mkdir -p "+QuotePath(dir)); err != nil {
		return "", err
	}
	return dir, rsync(ctx, h, strings.TrimSuffix(local, "/")+"/", h.SSH+":"+dir+"/")
}

// Pull mirrors the remote dir back over the local workdir. Edits made
// locally during the run are overwritten: the remote copy is the result.
func Pull(ctx context.Context, h home.Host, dir, local string) error {
	return rsync(ctx, h, h.SSH+":"+dir+"/", strings.TrimSuffix(local, "/")+"/")
}

// Check reports what the host is missing for remote workers.
func Check(ctx context.Context, h home.Host) []string {
	var problems []string
	for _, c := range []struct{ what, cmd string }{
		{"ssh", "true"},
		{"llm-relay presets", "llm-relay presets"},
		{"jarvis on PATH (gate hook)", "jarvis version"},
		{"writable root " + h.Root, "mkdir -p " + QuotePath(h.Root) + " && test -w " + QuotePath(h.Root)},
	} {
		if err := ssh(ctx, h, c.cmd); err != nil {
			problems = append(problems, c.what+": "+err.Error())
			if c.what == "ssh" {
				break
			}
		}
	}
	return problems
}

func ssh(ctx context.Context, h home.Host, command string) error {
	return run(ctx, "ssh", append(sshArgs(h), command)...)
}

func rsync(ctx context.Context, h home.Host, from, to string) error {
	return run(ctx, "rsync", "-az", "--delete", "-e", "ssh -o BatchMode=yes -o ConnectTimeout=15", from, to)
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return fmt.Errorf("%s: %w: %s", name, err, msg)
	}
	return nil
}
