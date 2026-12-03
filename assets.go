// Package jarvis carries the files `jarvis init` seeds a new home with: the
// director's CLAUDE.md and the held-out eval set. Keeping them in the binary
// lets the source checkout and the home (tasks, memory journal, briefs) be
// different directories.
package jarvis

import "embed"

// Director is the director session's CLAUDE.md.
//
//go:embed CLAUDE.md
var Director []byte

// Evals holds evals/cases and evals/fixtures.
//
//go:embed evals/cases evals/fixtures
var Evals embed.FS
