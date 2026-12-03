// Package fakebin installs stand-in executables on PATH for tests, so the
// runner, verify and sleep paths run end to end without calling a model.
package fakebin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Install writes an executable shell script named name and prepends its
// directory to PATH for the duration of the test.
func Install(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// ClaudeResult is a fake llm-relay that prints a claude stream-json result.
// structured is raw JSON (or "" for none); it also records argv and stdin.
func ClaudeResult(t *testing.T, text, structured string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.log")
	so := ""
	if structured != "" {
		so = `,"structured_output":` + structured
	}
	Install(t, "llm-relay", `echo "ARGS $*" >> '`+log+`'
cat >> '`+log+`'
echo
echo '{"type":"system","subtype":"init","session_id":"sess-1","model":"fake-model"}'
echo '{"type":"result","subtype":"success","is_error":false,"result":`+quote(text)+`,"session_id":"sess-1","total_cost_usd":0.01,"usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":20}`+so+`}'
`)
	return log
}

func quote(s string) string {
	out := []byte{'"'}
	for _, r := range s {
		switch r {
		case '"', '\\':
			out = append(out, '\\', byte(r))
		case '\'':
			out = append(out, []byte(`'"'"'`)...)
		case '\n':
			out = append(out, '\\', 'n')
		default:
			out = append(out, string(r)...)
		}
	}
	return string(append(out, '"'))
}

// LocalSSH makes host an alias of this machine: ssh runs its last argument
// with sh, and rsync drops the "host:" prefix and copies locally.
func LocalSSH(t *testing.T, host string) {
	t.Helper()
	real, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync not installed")
	}
	Install(t, "ssh", `for a; do last=$a; done; exec sh -c "$last"`)
	Install(t, "rsync", `n=$#
while [ "$n" -gt 0 ]; do a=$1; shift; case $a in `+host+`:*) a=${a#`+host+`:};; esac; set -- "$@" "$a"; n=$((n-1)); done
exec '`+real+`' "$@"`)
}
