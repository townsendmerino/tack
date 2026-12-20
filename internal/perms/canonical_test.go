package perms

import "testing"

// TestCanonical: spacing, line breaks and comments are not the command line; operators, pipes, redirections and quoting
// are.
func TestCanonical(t *testing.T) {
	same := [][2]string{
		{"go test ./...", "  go   test ./...  "},
		{"go test ./...", "go test ./... # again"},
		{"a && b", "a &&\n b"},
	}
	for _, p := range same {
		if Canonical(p[0]) != Canonical(p[1]) {
			t.Errorf("%q and %q differ: %q, %q", p[0], p[1], Canonical(p[0]), Canonical(p[1]))
		}
	}
	differ := [][2]string{
		{"a && b", "a || b"}, {"a | b", "a && b"}, {"a", "a > f"}, {"a b", "a 'b c'"}, {"go test ./a", "go test ./b"},
	}
	for _, p := range differ {
		if Canonical(p[0]) == Canonical(p[1]) {
			t.Errorf("%q and %q are one line: %q", p[0], p[1], Canonical(p[0]))
		}
	}
	if got := Canonical("a 'unterminated"); got != "a 'unterminated" {
		t.Errorf("a line that does not parse is %q", got)
	}
}
