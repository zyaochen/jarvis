//go:build live

package sleep

import (
	"context"
	"testing"
)

// go test -tags live -run TestDoctorLive ./internal/sleep
func TestDoctorLive(t *testing.T) {
	lines, texts := skillsDoctor(context.Background(), "2026-11-27")
	for _, l := range lines {
		t.Log(l)
	}
	for _, x := range texts {
		t.Log(clipText(x, 800))
	}
}
