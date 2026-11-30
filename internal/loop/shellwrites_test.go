package loop

import "testing"

func TestShellWrites(t *testing.T) {
	cases := map[string]bool{
		"cat a.go":                              false,
		"grep -rn foo . > /dev/null 2>&1":       false,
		"go test ./... > /tmp/out.txt":          false,
		"go test ./... 2>&1 | tee /tmp/log":     false,
		"sed -n '1,20p' a.go":                   false,
		"perl -Mstrict -ne 'print' a.go":        false,
		"go build ./... >&2":                    false,
		"git diff":                              false,
		"go test ./...":                         false,
		"echo x > a.go":                         true,
		"printf '%s' x >> notes.txt":            true,
		"cat > a.go <<'EOF'\npackage a\nEOF":    true,
		"sed -i 's/a/b/' a.go":                  true,
		"sed -Ei.bak 's/a/b/' a.go":             true,
		"perl -pi -e 's/a/b/' a.go":             true,
		"echo x | tee a.go":                     true,
		"patch -p1 < fix.diff":                  true,
		"git apply fix.diff":                    true,
		"git -C . checkout -- a.go":             true,
		"cp a.go b.go":                          true,
		"gofmt -w a.go":                         true,
		"go mod tidy":                           true,
		"dd if=/dev/zero of=a.bin count=1":      true,
		"echo x > \"$F\"":                       true, // a target the replay cannot read counts
		"cd sub && go vet ./... && echo ok > r": true,
	}
	for cmd, want := range cases {
		if got := ShellWrites(cmd); got != want {
			t.Errorf("ShellWrites(%q) = %v, want %v", cmd, got, want)
		}
	}
}
