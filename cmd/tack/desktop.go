package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

const desktopBinaryName = "tack-desktop"

// desktopLauncher locates and runs the separate tack-desktop binary (ADR-015) so cmd/tack keeps its static Linux build
// and lean dependency graph while offering `tack desktop [flags]`.
type desktopLauncher struct {
	exePath  func() (string, error)
	lookPath func(string) (string, error)
	stdin    io.Reader
	run      func(bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) error
}

func defaultDesktopLauncher() desktopLauncher {
	return desktopLauncher{
		exePath:  os.Executable,
		lookPath: exec.LookPath,
		stdin:    os.Stdin,
		run: func(bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
			cmd := exec.Command(bin, args...)
			cmd.Stdin = stdin
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			return cmd.Run()
		},
	}
}

func desktopCmd(args []string, stdout, stderr io.Writer) int {
	return defaultDesktopLauncher().exec(args, stdout, stderr)
}

func (l desktopLauncher) exec(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		desktopUsage(stdout)
		return 0
	}
	bin, err := l.resolveBinary()
	if err != nil {
		fmt.Fprintf(stderr, "tack desktop: %v\n", err)
		fmt.Fprintln(stderr, `build it with: (cd apps/desktop && CGO_ENABLED=0 GOWORK=off go build -ldflags="-s -w" -tags "purego production" -o ~/.local/bin/tack-desktop .)`)
		return 1
	}
	if err := l.run(bin, args, l.stdin, stdout, stderr); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(stderr, "tack desktop: %v\n", err)
		return 1
	}
	return 0
}

func (l desktopLauncher) resolveBinary() (string, error) {
	if l.exePath != nil {
		if exe, err := l.exePath(); err == nil && exe != "" {
			if sib := filepath.Join(filepath.Dir(exe), desktopBinaryName); isExecutableFile(sib) {
				return sib, nil
			}
			if realExe, err := filepath.EvalSymlinks(exe); err == nil && realExe != exe {
				if sib := filepath.Join(filepath.Dir(realExe), desktopBinaryName); isExecutableFile(sib) {
					return sib, nil
				}
			}
		}
	}
	if l.lookPath != nil {
		if found, err := l.lookPath(desktopBinaryName); err == nil && found != "" {
			return found, nil
		}
	}
	return "", fmt.Errorf("%s binary not found beside tack or in PATH", desktopBinaryName)
}

func isExecutableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode()&0o111 != 0
}

func desktopUsage(w io.Writer) {
	fmt.Fprint(w, `usage:
  tack desktop [-workspace DIR] [-mode plan|ask|edits|auto] [-session ID] [-config FILE] [-state-dir DIR] [-skin NAME]

Launch the tack-desktop FluidUI desktop client (beside the tack binary or on PATH),
auto-spawning the per-user daemon if needed.
`)
}
