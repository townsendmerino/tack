package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDesktopHelp(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{{"desktop", "-h"}, {"desktop", "--help"}, {"help", "desktop"}} {
		var out, errBuf bytes.Buffer
		code := dispatch(argv, &out, &errBuf)
		if code != 0 {
			t.Fatalf("dispatch(%v) = %d, stderr=%q", argv, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "tack desktop") {
			t.Fatalf("dispatch(%v) output %q missing usage header", argv, out.String())
		}
	}
}

func TestDesktopLauncherResolutionAndForwarding(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tackExe := filepath.Join(dir, "tack")
	sibDesktop := filepath.Join(dir, desktopBinaryName)
	if err := os.WriteFile(tackExe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Non-executable sibling file must NOT be chosen (perturbs permission check).
	if err := os.WriteFile(sibDesktop, []byte("not-exec"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathDesktop := filepath.Join(t.TempDir(), desktopBinaryName)
	var gotBin string
	var gotArgs []string
	l := desktopLauncher{
		exePath: func() (string, error) { return tackExe, nil },
		lookPath: func(name string) (string, error) {
			if name == desktopBinaryName {
				return pathDesktop, nil
			}
			return "", errors.New("not found")
		},
		run: func(bin string, args []string, _ io.Reader, _, _ io.Writer) error {
			gotBin = bin
			gotArgs = slices.Clone(args)
			return nil
		},
	}

	// 1. While sibling is 0644 (non-executable), falls back to PATH.
	var out, errBuf bytes.Buffer
	if code := l.exec([]string{"-workspace", "/tmp/demo", "-mode", "plan"}, &out, &errBuf); code != 0 {
		t.Fatalf("fallback to PATH exited %d: %s", code, errBuf.String())
	}
	if gotBin != pathDesktop {
		t.Fatalf("with 0644 sibling, got bin=%q, want PATH %q", gotBin, pathDesktop)
	}
	if !slices.Equal(gotArgs, []string{"-workspace", "/tmp/demo", "-mode", "plan"}) {
		t.Fatalf("forwarded args = %v", gotArgs)
	}

	// 2. Once sibling is executable (0755), sibling wins over PATH — even through a symlinked tack binary.
	if err := os.Chmod(sibDesktop, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := t.TempDir()
	symlinkTack := filepath.Join(linkDir, "tack")
	if err := os.Symlink(tackExe, symlinkTack); err != nil {
		t.Fatal(err)
	}
	l.exePath = func() (string, error) { return symlinkTack, nil }
	if code := l.exec([]string{"-session", "s_01JTEST"}, &out, &errBuf); code != 0 {
		t.Fatalf("symlink sibling exec exited %d: %s", code, errBuf.String())
	}
	gotReal, _ := filepath.EvalSymlinks(gotBin)
	wantReal, _ := filepath.EvalSymlinks(sibDesktop)
	if gotReal != wantReal {
		t.Fatalf("got bin=%q (%q), want sibling %q (%q)", gotBin, gotReal, sibDesktop, wantReal)
	}

	// 3. When neither sibling nor PATH exists, returns exit 1 with build hint.
	empty := desktopLauncher{
		exePath:  func() (string, error) { return filepath.Join(t.TempDir(), "tack"), nil },
		lookPath: func(string) (string, error) { return "", errors.New("missing") },
	}
	errBuf.Reset()
	if code := empty.exec(nil, &out, &errBuf); code != 1 {
		t.Fatalf("missing binary exited %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "apps/desktop") {
		t.Fatalf("missing binary stderr %q lacks build hint", errBuf.String())
	}
}
