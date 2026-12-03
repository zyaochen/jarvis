// Package fm reads and writes the small YAML-like frontmatter used by Jarvis
// files (TASK.md, episodes, proposals) and by Claude Code memory files.
//
// Supported shapes, one level deep only:
//
//	key: value
//	list:
//	  - item
//	group:
//	  sub: value      (stored as "group.sub")
package fm

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
)

// Doc is a parsed markdown file with frontmatter.
type Doc struct {
	order []string
	vals  map[string]string
	lists map[string][]string
	Body  string
}

// New returns an empty document.
func New() *Doc {
	return &Doc{vals: map[string]string{}, lists: map[string][]string{}}
}

// Get returns a scalar value ("" when absent).
func (d *Doc) Get(key string) string { return d.vals[key] }

// List returns a list value.
func (d *Doc) List(key string) []string { return d.lists[key] }

// Set stores a scalar, keeping first-insertion order.
func (d *Doc) Set(key, val string) {
	d.touch(key)
	d.vals[key] = val
}

// SetList stores a list, keeping first-insertion order.
func (d *Doc) SetList(key string, items []string) {
	d.touch(key)
	d.lists[key] = append([]string(nil), items...)
}

func (d *Doc) touch(key string) {
	if _, ok := d.vals[key]; ok {
		return
	}
	if _, ok := d.lists[key]; ok {
		return
	}
	d.order = append(d.order, key)
}

// Parse splits frontmatter from body. Text without frontmatter becomes Body.
func Parse(text string) (*Doc, error) {
	d := New()
	if !strings.HasPrefix(text, "---\n") {
		d.Body = text
		return d, nil
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if strings.HasSuffix(rest, "\n---") {
			end = len(rest) - len("\n---")
		} else {
			return nil, fmt.Errorf("frontmatter not closed")
		}
	}
	if err := d.parseHeader(rest[:end]); err != nil {
		return nil, err
	}
	if body := rest[end:]; len(body) > len("\n---\n") {
		d.Body = body[len("\n---\n"):]
	}
	return d, nil
}

func (d *Doc) parseHeader(header string) error {
	sc := bufio.NewScanner(strings.NewReader(header))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	parent := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		trimmed := strings.TrimSpace(line)
		switch {
		case indented && parent != "" && strings.HasPrefix(trimmed, "- "):
			d.touch(parent)
			d.lists[parent] = append(d.lists[parent], unquote(strings.TrimPrefix(trimmed, "- ")))
		case indented && parent != "":
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				return fmt.Errorf("bad frontmatter line %q", line)
			}
			d.Set(parent+"."+strings.TrimSpace(k), unquote(strings.TrimSpace(v)))
		default:
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				return fmt.Errorf("bad frontmatter line %q", line)
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if v == "" {
				parent = k
				continue
			}
			parent = ""
			d.Set(k, unquote(v))
		}
	}
	return sc.Err()
}

// unquote reads a value written by quote, or a plain YAML-style quoted scalar.
func unquote(s string) string {
	if len(s) < 2 {
		return s
	}
	switch {
	case s[0] == '"' && s[len(s)-1] == '"':
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		if !strings.Contains(s[1:len(s)-1], `"`) {
			return s[1 : len(s)-1]
		}
	case s[0] == '\'' && s[len(s)-1] == '\'' && !strings.Contains(s[1:len(s)-1], "'"):
		return s[1 : len(s)-1]
	}
	return s
}

// String renders the document back to text.
func (d *Doc) String() string {
	var b strings.Builder
	b.WriteString("---\n")
	written := map[string]bool{}
	for _, k := range d.order {
		if items, ok := d.lists[k]; ok {
			fmt.Fprintf(&b, "%s:\n", k)
			for _, it := range items {
				fmt.Fprintf(&b, "  - %s\n", quote(it))
			}
			continue
		}
		group, _, nested := strings.Cut(k, ".")
		if !nested {
			fmt.Fprintf(&b, "%s: %s\n", k, quote(d.vals[k]))
			continue
		}
		if written[group] {
			continue
		}
		written[group] = true
		fmt.Fprintf(&b, "%s:\n", group)
		for _, k2 := range d.order {
			if g2, s2, ok := strings.Cut(k2, "."); ok && g2 == group {
				fmt.Fprintf(&b, "  %s: %s\n", s2, quote(d.vals[k2]))
			}
		}
	}
	b.WriteString("---\n")
	b.WriteString(d.Body)
	return b.String()
}

// quote keeps a value byte-exact across a round trip: values that would be
// trimmed, split over lines or mistaken for a quoted scalar are escaped.
func quote(s string) string {
	if s != strings.TrimSpace(s) || strings.ContainsAny(s, "\n\r\t") || strings.HasPrefix(s, `"`) || strings.HasPrefix(s, "'") {
		return strconv.Quote(s)
	}
	return s
}
