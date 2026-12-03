package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/fakebin"
	"github.com/zyaochen/jarvis/internal/home"
)

func cfg() home.Config {
	c := home.Default()
	c.Presets["cur"] = home.Preset{Client: "cursor", Family: "grok", Tier: "strong", Model: "grok-4.7"}
	return c
}

func TestArgv(t *testing.T) {
	cases := []struct {
		spec Spec
		want []string
		not  []string
	}{
		{Spec{Preset: "cta", Effort: "high", PermissionMode: "bypassPermissions", Settings: "{}"},
			[]string{"llm-relay run cta -p --output-format stream-json --verbose", "--effort high", "--permission-mode bypassPermissions", "--settings {}"}, []string{"--bare"}},
		{Spec{Preset: "ccl", Effort: "low", Bare: true, NoPersist: true, NoTools: true, Schema: `{"type":"object"}`},
			[]string{"--bare", "--no-session-persistence", "--tools ", `--json-schema {"type":"object"}`}, nil},
		{Spec{Preset: "cta", ReadOnly: true, PermissionMode: "bypassPermissions"},
			[]string{"--permission-mode dontAsk", "--allowedTools Read,Grep,Glob"}, []string{"bypassPermissions"}},
		{Spec{Preset: "cxr", Effort: "max", NoPersist: true, SchemaFile: "/s.json"},
			[]string{"llm-relay run cxr exec --json --skip-git-repo-check -s workspace-write", `model_reasoning_effort="xhigh"`, "--output-schema /s.json", "--ephemeral"}, nil},
		{Spec{Preset: "cxr", ReadOnly: true}, []string{"-s read-only"}, nil},
		{Spec{Preset: "cta", Lean: true, Role: "builder"}, []string{"--tools Bash,Read,Edit,Write,Glob,Grep --disable-slash-commands --strict-mcp-config"}, []string{"--bare", "Agent"}},
		{Spec{Preset: "cta", Lean: true, Role: "researcher", ReadOnly: true, Agents: "{}"}, []string{"--tools Bash,Read,Glob,Grep,WebFetch,WebSearch,Agent"}, []string{"Edit"}},
		{Spec{Preset: "cta", Resume: "sess-9"}, []string{"--resume sess-9"}, nil},
		{Spec{Preset: "ccl", Lean: true, NoTools: true}, []string{"--tools "}, []string{"--strict-mcp-config"}},
		{Spec{Preset: "cxr", PermissionMode: "bypassPermissions"}, []string{"-s workspace-write"}, []string{"danger-full-access"}},
		{Spec{Preset: "cur", Effort: "high", PermissionMode: "bypassPermissions"},
			[]string{"cursor-agent -p --output-format stream-json --model grok-4.7[effort=high] --force"}, nil},
	}
	for _, c := range cases {
		argv, err := Argv(cfg(), c.spec)
		if err != nil {
			t.Fatalf("%+v: %v", c.spec, err)
		}
		got := strings.Join(argv, " ")
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("argv %q missing %q", got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("argv %q must not contain %q", got, n)
			}
		}
	}
	if _, err := Argv(cfg(), Spec{Preset: "nope"}); err == nil {
		t.Error("unknown preset must fail")
	}
	if _, err := Argv(cfg(), Spec{Preset: "cta", Effort: "ultra"}); err == nil {
		t.Error("bad effort must fail")
	}
}

func TestRunRecordsClaudeResult(t *testing.T) {
	log := fakebin.ClaudeResult(t, "done: wrote x.go", `{"ok":true}`)
	out := t.TempDir()
	res, err := Run(context.Background(), cfg(), Spec{Preset: "cta", Role: "builder", Prompt: "build it", Cwd: t.TempDir(), OutDir: out, Name: "1-builder"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Text != "done: wrote x.go" || res.Session != "sess-1" || res.TokensIn != 150 || res.TokensOut != 20 || string(res.Structured) != `{"ok":true}` {
		t.Fatalf("result: %+v", res)
	}
	for _, f := range []string{"1-builder.jsonl", "1-builder.json", "1-builder.md"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("missing record %s", f)
		}
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "build it") {
		t.Errorf("prompt must reach the client on stdin:\n%s", calls)
	}
}

func TestRunReportsFailure(t *testing.T) {
	fakebin.Install(t, "llm-relay", `echo '{"type":"result","subtype":"error_max_turns","is_error":true,"result":"ran out"}'; exit 1`)
	res, err := Run(context.Background(), cfg(), Spec{Preset: "cta", Prompt: "x", Cwd: t.TempDir(), OutDir: t.TempDir(), Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Error, "error_max_turns") {
		t.Fatalf("failure not surfaced: %+v", res)
	}
}

func TestParseCodex(t *testing.T) {
	var r Result
	for _, l := range []string{
		`{"type":"thread.started","thread_id":"th-1"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"{\"verdict\":\"pass\",\"findings\":[]}"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":1000,"output_tokens":10,"reasoning_output_tokens":5}}`,
	} {
		parseCodex([]byte(l), &r)
	}
	if r.Session != "th-1" || r.TokensIn != 1000 || r.TokensOut != 15 || !strings.Contains(string(r.Structured), "pass") {
		t.Fatalf("codex parse: %+v", r)
	}
	parseCodex([]byte(`{"type":"turn.failed","error":{"message":"401 Unauthorized"}}`), &r)
	if !strings.Contains(r.Error, "401") {
		t.Fatalf("turn.failed not surfaced: %+v", r)
	}
}

func TestParseClaudeUsageWithoutResult(t *testing.T) {
	var res Result
	for _, l := range []string{
		`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5,"output_tokens":3}}}`,
		`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5,"output_tokens":3}}}`,
		`{"type":"assistant","message":{"id":"m2","usage":{"input_tokens":1,"cache_read_input_tokens":200,"cache_creation_input_tokens":0,"output_tokens":7}}}`,
	} {
		parseClaude([]byte(l), &res)
	}
	if res.TokensIn != 316 || res.TokensOut != 10 || !res.Partial {
		t.Fatalf("timeout totals: in=%d out=%d partial=%v", res.TokensIn, res.TokensOut, res.Partial)
	}
	parseClaude([]byte(`{"type":"result","subtype":"success","result":"ok","total_cost_usd":0.5,"usage":{"input_tokens":2,"cache_read_input_tokens":300,"cache_creation_input_tokens":5,"output_tokens":11}}`), &res)
	if res.TokensIn != 307 || res.TokensOut != 11 || res.Partial || res.CostUSD != 0.5 {
		t.Fatalf("result must win: %+v", res)
	}
}
