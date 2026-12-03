package remote_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
	"github.com/zyaochen/jarvis/internal/remote"
	"github.com/zyaochen/jarvis/internal/runner"
)

func fakeHost(t *testing.T) home.Host {
	t.Helper()
	fakebin.LocalSSH(t, "fakehost")
	return home.Host{SSH: "fakehost", Root: filepath.Join(t.TempDir(), "jarvis remote")}
}

func TestRemoteRoundTrip(t *testing.T) {
	h := fakeHost(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	fakebin.Install(t, "llm-relay", `echo "PWD $PWD ROLE $JARVIS_ROLE ARGS $*" >> '`+log+`'
cat >> '`+log+`'
echo made > out.txt
rm -f old.txt
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
`)
	local := t.TempDir()
	if err := os.WriteFile(filepath.Join(local, "old.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := remote.Push(ctx, h, "t1", local)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); err != nil {
		t.Fatalf("push did not copy the workdir: %v", err)
	}
	cfg := home.Config{Presets: map[string]home.Preset{"cta": {Client: "claude", Family: "claude"}}}
	res, err := runner.Run(ctx, cfg, runner.Spec{Preset: "cta", Role: "builder", Prompt: "it's the prompt", Cwd: t.TempDir(),
		Settings: `{"hooks":"jarvis gate"}`, Remote: &h, RemoteDir: dir, OutDir: t.TempDir(), Name: "1-builder"})
	if err != nil || !res.OK || res.Host != "fakehost" {
		t.Fatalf("remote run: %+v %v", res, err)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{"PWD " + dir, "ROLE builder", "jarvis gate", "it's the prompt"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("remote call lacks %q:\n%s", want, calls)
		}
	}
	if err := remote.Pull(ctx, h, dir, local); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(local, "out.txt")); err != nil || string(raw) != "made\n" {
		t.Errorf("pull did not bring out.txt back: %q %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(local, "old.txt")); !os.IsNotExist(err) {
		t.Error("pull must mirror deletions")
	}
}

func TestCheckReportsMissingTools(t *testing.T) {
	h := fakeHost(t)
	fakebin.Install(t, "llm-relay", `exit 0`)
	t.Setenv("PATH", filepath.Dir(must(exec.LookPath("llm-relay")))+string(os.PathListSeparator)+
		filepath.Dir(must(exec.LookPath("ssh")))+string(os.PathListSeparator)+"/usr/bin:/bin")
	problems := remote.Check(context.Background(), h)
	if len(problems) != 1 || !strings.Contains(problems[0], "jarvis") {
		t.Fatalf("want only the missing jarvis reported, got %q", problems)
	}
}

func TestQuote(t *testing.T) {
	out, err := exec.Command("sh", "-c", "printf %s "+remote.Quote(`a b'c"$d`)).Output()
	if err != nil || string(out) != `a b'c"$d` {
		t.Fatalf("quote round trip: %q %v", out, err)
	}
}

func TestQuotePathKeepsRemoteHome(t *testing.T) {
	out, err := exec.Command("sh", "-c", "HOME=/h; printf %s "+remote.QuotePath("~/a b")).Output()
	if err != nil || string(out) != "/h/a b" {
		t.Fatalf("~/ must expand to the remote home: %q %v", out, err)
	}
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}
