// Package redact masks secrets and addresses before text leaves the machine
// for a model, or lands in an episode, fact or brief.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

const mask = "[REDACTED]"

type rule struct {
	re   *regexp.Regexp
	keep int // capture group kept verbatim before the mask (0 = none)
}

var rules = []rule{
	{re: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{re: regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`)},
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	{re: regexp.MustCompile(`\b(sk|pk|rk)-[A-Za-z0-9_-]{16,}`)},
	{re: regexp.MustCompile(`\b(ghp|gho|ghs|ghu|github_pat)_[A-Za-z0-9_]{20,}`)},
	{re: regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{re: regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{re: regexp.MustCompile(`\b[ut]-[A-Za-z0-9_-]{30,}`)},
	{re: regexp.MustCompile(`(?i)((?:api[_-]?key|secret|token|passw(?:or)?d|pwd|access[_-]?key|private[_-]?key|cookie|authorization|credential)s?["']?\s*[:=]\s*["']?)[^\s"',;]{6,}`), keep: 1},
	{re: regexp.MustCompile(`(?i)(://[^/\s:@]+:)[^@\s/]{3,}@`), keep: 1},
	{re: regexp.MustCompile(`\b(?:25[0-5]|2[0-4]\d|1?\d?\d)(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}\b`)},
}

var longToken = regexp.MustCompile(`[A-Za-z0-9+/_=-]{32,}`)

// String masks secrets in s.
func String(s string) string {
	for _, r := range rules {
		s = r.re.ReplaceAllStringFunc(s, func(m string) string {
			if r.keep > 0 {
				sub := r.re.FindStringSubmatch(m)
				return sub[r.keep] + mask
			}
			if isLoopback(m) {
				return m
			}
			return mask
		})
	}
	return longToken.ReplaceAllStringFunc(s, func(m string) string {
		if looksRandom(m) {
			return mask
		}
		return m
	})
}

func isLoopback(m string) bool {
	return m == "127.0.0.1" || m == "0.0.0.0"
}

// looksRandom flags long mixed-case alphanumerics (keys, app secrets) while
// keeping lowercase hex such as git SHAs and checksums, and path-like words.
func looksRandom(s string) bool {
	if strings.ContainsAny(s, "/") && strings.Count(s, "/") > 2 {
		return false
	}
	var upper, lower, digit int
	for _, r := range s {
		switch {
		case unicode.IsUpper(r):
			upper++
		case unicode.IsLower(r):
			lower++
		case unicode.IsDigit(r):
			digit++
		}
	}
	return upper >= 3 && lower >= 3 && digit >= 3
}
