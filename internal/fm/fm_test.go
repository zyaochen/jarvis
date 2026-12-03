package fm

import "testing"

func TestRoundTrip(t *testing.T) {
	src := "---\nname: block-edits\ndescription: \"edit: by block\"\nmetadata:\n  type: feedback\n  source: jarvis-sleep\naccept:\n  - go test ./...\n  - grep -q 'x: y' f\n---\n\nbody line\n"
	d, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if d.Get("description") != "edit: by block" || d.Get("metadata.type") != "feedback" || len(d.List("accept")) != 2 || d.List("accept")[1] != "grep -q 'x: y' f" {
		t.Fatalf("parse: %+v", d)
	}
	again, err := Parse(d.String())
	if err != nil {
		t.Fatal(err)
	}
	if again.Get("metadata.source") != "jarvis-sleep" || again.Body != "\nbody line\n" || again.List("accept")[0] != "go test ./..." {
		t.Fatalf("round trip lost data:\n%s", d.String())
	}
}

func TestNoFrontmatter(t *testing.T) {
	d, err := Parse("# just markdown\n")
	if err != nil || d.Body != "# just markdown\n" {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := Parse("---\nname: x\n"); err == nil {
		t.Fatal("unclosed frontmatter must error")
	}
}

func TestValuesRoundTripByteExact(t *testing.T) {
	vals := []string{`test "$(printf "a b  c\nd\n" | go run .)" = 4`, `"$x" = "y"`, `'a' && 'b'`, " padded ", "two\nlines", "plain: colon"}
	d, _ := Parse("")
	d.SetList("accept", vals)
	d.Set("desc", vals[1])
	again, err := Parse(d.String())
	if err != nil {
		t.Fatal(err)
	}
	got := again.List("accept")
	for i, v := range vals {
		if i >= len(got) || got[i] != v {
			t.Fatalf("item %d: got %q want %q\n%s", i, got, v, d.String())
		}
	}
	if again.Get("desc") != vals[1] {
		t.Fatalf("desc %q", again.Get("desc"))
	}
}
