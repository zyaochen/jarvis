// Package variant names what shaped a run: the jarvis build, the director
// instructions, the profile and the playbook in effect. Every run records it
// so a change to any of them can be compared on outcomes later.
package variant

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime/debug"

	"github.com/zyaochen/jarvis/internal/home"
)

// Current is the variant in effect now for a task following playbook ("" for none).
func Current(playbook string) map[string]string {
	v := map[string]string{
		"jarvis":   Build(),
		"director": FileHash(home.Path("CLAUDE.md")),
		"profile":  FileHash(home.Path("PROFILE.md")),
	}
	if playbook != "" {
		v["playbook"] = playbook + "@" + FileHash(home.Path("playbooks", playbook+".md"))
	}
	return v
}

// Build is the jarvis binary's version: the module version when installed
// with go install, else the VCS revision (+dirty), else "dev".
func Build() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "+dirty"
	}
	return rev
}

// FileHash is the first 8 hex digits of the file's sha256, or "none".
func FileHash(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "none"
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:4])
}
