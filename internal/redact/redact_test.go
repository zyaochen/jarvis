package redact

import (
	"strings"
	"testing"
)

func TestStringMasksSecrets(t *testing.T) {
	secrets := []string{
		"sk-ant-api03-AbCdEfGhIjKlMnOpQrStUv",
		"ghp_abcdefghijklmnopqrstuvwxyz0123",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", // gitleaks:allow (fake fixture)
		"AKIAIOSFODNN7EXAMPLE",
		"u-7Hg3kLp9QzX2vB8nM4rT6yW1cE5aD0fJ",
		"Z9xQ4mK2pL7vN3bR8tY6wE1uI5oA0sDfGhJk",
		"10.37.12.4",
		"hunter2secret", // gitleaks:allow (fake fixture)
		"xoxb-1234567890-abcdefghij",
	}
	in := strings.Join([]string{
		"export ANTHROPIC_API_KEY=" + secrets[0],
		"token: " + secrets[1],
		"Authorization: Bearer " + secrets[2],
		"aws " + secrets[3],
		"lark " + secrets[4],
		"app_secret " + secrets[5],
		"ssh root@" + secrets[6],
		"password=" + secrets[7],
		"slack " + secrets[8],
	}, "\n")
	out := String(in)
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("secret %q survived:\n%s", s, out)
		}
	}
	if !strings.Contains(out, "ANTHROPIC_API_KEY=") {
		t.Errorf("key name should be kept for context:\n%s", out)
	}
}

func TestStringKeepsUsefulText(t *testing.T) {
	keep := []string{
		"commit d46736c4a9f0b1e2c3d4e5f60718293a4b5c6d7e",
		"listen 127.0.0.1:18765",
		"path /Users/me/code/llm-relay/launch_test.go",
		"中文说明保持不变",
		"TestBuildLaunchCodex passed",
	}
	for _, s := range keep {
		if got := String(s); got != s {
			t.Errorf("String(%q) = %q, want unchanged", s, got)
		}
	}
}
