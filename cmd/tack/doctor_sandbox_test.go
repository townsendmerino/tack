//go:build darwin && sandboxtest

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDoctorBuildsInTheSandbox: tack doctor's build check runs go build in the real Seatbelt profile: a module that builds
// passes, and one with a compile error fails as the code's, not the environment's.
func TestDoctorBuildsInTheSandbox(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/w\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(ws, "w.go")
	for _, c := range []struct{ body, want string }{
		{"package w\n\nfunc Add(a, b int) int { return a + b }\n", "ok    build check: go build -o /dev/null ./... passed in the sandbox"},
		{"package w\n\nfunc Add(a, b int) int { return a + c }\n", "FAIL  build check: go build -o /dev/null ./...: the workspace does not build (exit 1): ./w.go:3:37: undefined: c"},
	} {
		if err := os.WriteFile(src, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
		if out := stdout.String(); !strings.Contains(out, c.want) || !strings.Contains(out, "ok    sandbox: a command runs in it") {
			t.Errorf("want %q and the sandbox ok in\n%s\nstderr: %s", c.want, out, stderr.String())
		}
	}
}

// TestDoctorMissingToolchainInTheSandbox: with no go on the PATH the sandbox's shell gets, the build check's failure is
// the environment's, as tack's own shell reports a program it cannot find (shell.EnvironmentFailure), in a real
// Seatbelt run, not a stand-in.
func TestDoctorMissingToolchainInTheSandbox(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/w\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin") // go lives elsewhere on every machine this runs on
	var stdout, stderr bytes.Buffer
	dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "FAIL  build check: go build -o /dev/null ./...: the environment: a program it needs is not installed") {
		t.Fatalf("want the environment named in\n%s\nstderr: %s", out, stderr.String())
	}
}

// TestAGoWorkNamingASiblingStillBuilds: in a workspace whose go.work names a sibling module outside the workspace (as
// every repository under ~/tmcode does), the build check runs in the real Seatbelt profile with GOWORK=off and passes,
// where Go would otherwise read the sibling and the sandbox refuse it.
func TestAGoWorkNamingASiblingStillBuilds(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws, sib := filepath.Join(top, "a"), filepath.Join(top, "b")
	for dir, files := range map[string]map[string]string{
		ws:  {"go.mod": "module example.com/a\n\ngo 1.22\n", "a.go": "package a\n", "go.work": "go 1.22\n\nuse (\n\t.\n\t../b\n)\n"},
		sib: {"go.mod": "module example.com/b\n\ngo 1.22\n", "b.go": "package b\n"},
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	var stdout, stderr bytes.Buffer
	dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "ok    build check: go build -o /dev/null ./... passed in the sandbox") {
		t.Fatalf("the build check with a go.work naming a sibling:\n%s\nstderr: %s", out, stderr.String())
	}
}

// TestDoctorWithoutConfigStillChecksSandboxAndBuild: when config.toml does not exist yet, tack doctor prints a
// bootstrap hint on the config line and still runs the workspace checks (trust, instructions, sandbox, build check) in
// the real Seatbelt profile.
func TestDoctorWithoutConfigStillChecksSandboxAndBuild(t *testing.T) {
	missingCfg := filepath.Join(t.TempDir(), "missing-config.toml")
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/w\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "w.go"), []byte("package w\n\nfunc Ok() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"doctor", "-config", missingCfg, "-workspace", ws}, &stdout, &stderr)
	out := stdout.String()
	if code != exitError {
		t.Fatalf("exit %d, want %d:\n%s", code, exitError, out)
	}
	if strings.Contains(out, "nothing else was checked") {
		t.Fatalf("aborted early on missing config:\n%s", out)
	}
	for _, want := range []string{
		"FAIL  config:",
		"tack servers add",
		"README.md",
		"ok    trust:",
		"ok    sandbox: a command runs in it",
		"ok    build check: go build -o /dev/null ./... passed in the sandbox",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
