//go:build !darwin

package main

import (
	"fmt"
	"io"
)

func daemonInstall(_, _ string, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "tack daemon install: LaunchAgent installation is macOS-only")
	return exitError
}

func daemonUninstall(_, stderr io.Writer) int {
	fmt.Fprintln(stderr, "tack daemon uninstall: LaunchAgent installation is macOS-only")
	return exitError
}
