package loop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/tools"
)

// TestIsVerification: tack's shell parser decides, so go build, vet or test anywhere in a command line counts, through
// cd, &&, pipes and go -C, and text that only names them does not.
func TestIsVerification(t *testing.T) {
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: os.Getenv("PATH")}
	for cmd, want := range map[string]bool{
		"go build ./...":                      true,
		"go vet ./...":                        true,
		"cd internal/a && go test -run X ./.": true,
		"go test ./... 2>&1 | tail -20":       true,
		"go -C internal test ./...":           true,
		"echo go test":                        false,
		"go version":                          false,
		"gofmt -l .":                          false,
		"printf 'go build'":                   false,
		"go run ./cmd/x":                      false,
	} {
		if got := IsVerification(eng, nil, cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
	if IsVerification(nil, nil, "go test ./...") {
		t.Error("with no engine, nothing is a verification")
	}
}

// fakeTools is a directory holding an executable for each name, for a PATH on which the parser resolves them.
func fakeTools(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestIsVerificationBuiltins: beside Go's, a short list of other toolchains' builds and tests counts, parsed the same way,
// and their other subcommands do not.
func TestIsVerificationBuiltins(t *testing.T) {
	bin := fakeTools(t, "pytest", "python3", "npm", "pnpm", "cargo", "make", "ls")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	for cmd, want := range map[string]bool{
		"pytest":                          true,
		"pytest -x tests/test_a.py":       true,
		"cd web && pytest -q 2>&1 | tail": true,
		"python3 -m pytest -k thing":      true,
		"python3 -B -m pytest":            true,
		"npm test":                        true,
		"npm run test":                    true,
		"npm --prefix web test":           true,
		"pnpm test":                       true,
		"pnpm -C web run test":            true,
		"cargo build":                     true,
		"cargo test --release":            true,
		"cargo +nightly test":             true,
		"make test":                       true,
		"make -j4 test":                   true,
		"make -C sub test":                true,
		"python3 -m pip install x":        false,
		"python3 script.py pytest":        false,
		"npm install":                     false,
		"npm run lint":                    false,
		"pnpm add test":                   false,
		"cargo fmt":                       false,
		"cargo run -- test":               false,
		"make":                            false,
		"make install":                    false,
		"make -C test":                    false,
		"echo pytest":                     false,
		"ls test":                         false,
	} {
		if got := IsVerification(eng, nil, cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

// TestIsVerificationDeclared: a workspace's declared verification commands count, as their parsed program with at least
// their arguments; another program, or the same one with other arguments, does not.
func TestIsVerificationDeclared(t *testing.T) {
	root := t.TempDir()
	mustDo(t, os.MkdirAll(filepath.Join(root, "scripts"), 0o755))
	mustDo(t, os.WriteFile(filepath.Join(root, "scripts", "check.sh"), []byte("#!/bin/sh\n"), 0o755))
	bin := fakeTools(t, "just", "tox")
	eng := &perms.Engine{Root: root, Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	declared := []string{"./scripts/check.sh", "just verify", "cd web && tox -e py312"}
	for cmd, want := range map[string]bool{
		"./scripts/check.sh":           true,
		"./scripts/check.sh --fast":    true,
		"cd scripts && ./check.sh":     true,
		"just verify":                  true,
		"just verify unit":             true,
		"tox -e py312":                 true,
		"just":                         false,
		"just fmt":                     false,
		"tox -e lint":                  false,
		"echo ./scripts/check.sh":      false,
		"cat scripts/check.sh":         false,
		"go build ./...":               true, // Go's still count beside them
		"just verify && go test ./...": true,
	} {
		if got := IsVerification(eng, declared, cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
	if IsVerification(eng, nil, "just verify") {
		t.Error("an undeclared command counted")
	}
}

// TestVerifyRefusalText: with no declared command the refusal is Go's, byte for byte, so a registered screen's runs read
// as they did; a declared command is what the refusal asks for instead.
func TestVerifyRefusalText(t *testing.T) {
	v := verifyState{change: 2}
	if got, want := v.refusal(), "done refused: no build or test has run since your change at call 2. Run go build ./..., or go test on the package you changed, then call done."; got != want {
		t.Errorf("Go refusal changed:\n got %q\nwant %q", got, want)
	}
	v.last = &verification{call: 1, command: "go build ./...", exit: 0, tail: "ok"}
	if got, want := v.refusal(), "done refused: no build or test has run since your change at call 2. The last one, `go build ./...` at call 1, exited 0:\nok\nRun go build ./..., or go test on the package you changed, then call done."; got != want {
		t.Errorf("Go refusal changed:\n got %q\nwant %q", got, want)
	}
	d := verifyState{change: 2, counted: verifiers{first: "make check"}}
	if got, want := d.refusal(), "done refused: no build or test has run since your change at call 2. Run make check, this workspace's verification command, then call done."; got != want {
		t.Errorf("declared refusal:\n got %q\nwant %q", got, want)
	}
	u := verifyState{change: 2, counted: verifiers{first: "just verify", unusable: []string{"nosuch check"}}}
	if got, want := u.refusal(), "done refused: no build or test has run since your change at call 2. The declared verification command nosuch check names no program tack finds here, so it cannot count.\nRun just verify, this workspace's verification command, then call done."; got != want {
		t.Errorf("refusal with an unusable declared command:\n got %q\nwant %q", got, want)
	}
}

// TestVerifyNothingOnlyGoTest: "ran nothing" is read only off a go test alone; another verification beside it verified
// something, as a go build beside it does.
func TestVerifyNothingOnlyGoTest(t *testing.T) {
	bin := fakeTools(t, "make")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	noTests := tools.Result{Text: "?   \tx\t[no test files]\n"}
	for cmd, want := range map[string]bool{
		"go test ./...":                 true,
		"go test ./... && go vet ./...": false,
		"go test ./... && make test":    false,
		"make test":                     false,
	} {
		v := verifyState{counted: resolveVerifiers(eng, nil)}
		v.observe(1, "edit", nil, tools.Result{}, eng)
		in, _ := json.Marshal(map[string]string{"command": cmd})
		v.observe(2, "bash", in, noTests, eng)
		if v.last == nil {
			t.Fatalf("%q: not a verification", cmd)
		}
		if v.last.nothing != want {
			t.Errorf("%q: nothing %v, want %v", cmd, v.last.nothing, want)
		}
	}
}

// TestBuiltinsCountInPolyglotGoWorkspaces: built-in verifications for other toolchains also count when a root go.mod
// exists, so polyglot repositories can verify non-Go changes without custom [[verify]] rules.
func TestBuiltinsCountInPolyglotGoWorkspaces(t *testing.T) {
	bin := fakeTools(t, "make", "pytest", "npm", "pnpm", "yarn", "bun", "uv", "poetry", "cargo", "swift", "just")
	path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	goRoot, otherRoot := t.TempDir(), t.TempDir()
	mustDo(t, os.WriteFile(filepath.Join(goRoot, "go.mod"), []byte("module m\n"), 0o644))
	declared := []string{"just verify"}
	for _, c := range []struct {
		root string
		cmd  string
		want bool
	}{
		{goRoot, "make test", true},
		{goRoot, "make check", true},
		{goRoot, "make build", true},
		{goRoot, "pytest", true},
		{goRoot, "uv run pytest", true},
		{goRoot, "poetry run pytest -q", true},
		{goRoot, "npm test", true},
		{goRoot, "npm run build", true},
		{goRoot, "npm run typecheck", true},
		{goRoot, "pnpm run check", true},
		{goRoot, "yarn test", true},
		{goRoot, "yarn typecheck", true},
		{goRoot, "bun test", true},
		{goRoot, "bun run build", true},
		{goRoot, "cargo check", true},
		{goRoot, "swift test", true},
		{goRoot, "go test ./...", true},
		{goRoot, "just verify", true},
		{otherRoot, "make test", true},
		{otherRoot, "pytest", true},
		{otherRoot, "just verify", true},
		{goRoot, "npm install", false},
		{goRoot, "uv pip install x", false},
		{goRoot, "swift repl", false},
	} {
		eng := &perms.Engine{Root: c.root, Sandboxed: true, Path: path}
		if got := IsVerification(eng, declared, c.cmd); got != c.want {
			t.Errorf("%q with go.mod %v: %v, want %v", c.cmd, c.root == goRoot, got, c.want)
		}
	}
}

// mustDo stops the test on a setup step's error, so a failure names its cause.
func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestNewResolvesDeclaredOnce: New resolves the declared verification commands once, for the session: a line naming no
// program tack finds becomes a notice for the owner instead of being dropped without a word, the first usable line is
// what a refusal asks for, and a later turn reads what New resolved, not the PATH as it is then.
func TestNewResolvesDeclaredOnce(t *testing.T) {
	bin := fakeTools(t, "just")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	s := New(Config{Perms: eng, VerifyCommands: []string{"nosuch-tool check", "just verify"}, Tools: tools.New(tools.Options{})})
	if s.declared.first != "just verify" || len(s.declared.declared) != 1 || !slices.Equal(s.declared.unusable, []string{"nosuch-tool check"}) {
		t.Fatalf("resolved %+v", s.declared)
	}
	if len(s.cfg.Notices) != 1 || !strings.Contains(s.cfg.Notices[0], `"nosuch-tool check"`) {
		t.Errorf("notices %q", s.cfg.Notices)
	}
	mustDo(t, os.Remove(filepath.Join(bin, "just")))
	if v := s.turnVerifiers(); len(v.declared) != 1 || v.first != "just verify" {
		t.Errorf("a later turn re-resolved: %+v", v)
	}
	if New(Config{Perms: eng, Tools: tools.New(tools.Options{})}).cfg.Notices != nil {
		t.Error("notices with nothing declared")
	}
}

func TestVerifyAdviceMatchesWorkspaceMarkers(t *testing.T) {
	cases := []struct {
		marker string
		edit   string
		want   string
	}{
		{"Cargo.toml", "src/lib.rs", "cargo test"},
		{"pyproject.toml", "app.py", "pytest"},
		{"pytest.ini", "test_app.py", "pytest"},
		{"package.json", "index.ts", "npm test"},
		{"go.mod", "main.go", VerifyAdvice},
		{"", "script.rb", "call done again"},
	}
	for _, tc := range cases {
		root := t.TempDir()
		if tc.marker != "" {
			mustDo(t, os.WriteFile(filepath.Join(root, tc.marker), []byte("x\n"), 0o644))
		}
		eng := &perms.Engine{Root: root, Sandboxed: true, Path: os.Getenv("PATH")}
		v := verifyState{counted: resolveVerifiers(eng, nil)}
		in, _ := json.Marshal(map[string]string{"path": tc.edit})
		v.observe(1, "edit", in, tools.Result{}, eng)
		got := v.refusal()
		if !strings.Contains(got, tc.want) {
			t.Errorf("marker %q, edit %q: refusal %q lacks %q", tc.marker, tc.edit, got, tc.want)
		}
		if tc.marker != "go.mod" && strings.Contains(got, "go build ./...") {
			t.Errorf("marker %q, edit %q: refusal gave Go-only advice: %q", tc.marker, tc.edit, got)
		}
	}
}

func TestVerifyDoneAllowsPureDocumentationEdits(t *testing.T) {
	root := t.TempDir()
	mustDo(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n"), 0o644))
	eng := &perms.Engine{Root: root, Sandboxed: true, Path: os.Getenv("PATH")}
	for _, doc := range []string{"README.md", "docs/notes.txt", "CHANGELOG.rst", "manual.adoc"} {
		v := verifyState{counted: resolveVerifiers(eng, nil)}
		in, _ := json.Marshal(map[string]string{"path": doc})
		v.observe(1, "edit", in, tools.Result{}, eng)
		if v.refuses(true) || v.finish() != "done" {
			t.Errorf("pure doc edit %q: refuses=%v, finish=%q", doc, v.refuses(true), v.finish())
		}
	}
	// Mixed code + doc edit without verification still refuses.
	v := verifyState{counted: resolveVerifiers(eng, nil)}
	codeIn, _ := json.Marshal(map[string]string{"path": "pkg/a.go"})
	docIn, _ := json.Marshal(map[string]string{"path": "README.md"})
	v.observe(1, "edit", codeIn, tools.Result{}, eng)
	v.observe(2, "write", docIn, tools.Result{}, eng)
	if !v.refuses(true) {
		t.Error("code edit followed by doc edit did not refuse done")
	}
	// Build/dependency .txt files still require verification.
	for _, buildTxt := range []string{"CMakeLists.txt", "requirements.txt"} {
		vb := verifyState{counted: resolveVerifiers(eng, nil)}
		in, _ := json.Marshal(map[string]string{"path": buildTxt})
		vb.observe(1, "edit", in, tools.Result{}, eng)
		if !vb.refuses(true) {
			t.Errorf("%q was exempted as pure documentation", buildTxt)
		}
	}
}
