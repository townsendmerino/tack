//go:build darwin

package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const launchAgentLabel = "dev.tack.daemon"

// launchAgentPath is ~/Library/LaunchAgents/dev.tack.daemon.plist.
func launchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist"), nil
}

// launchAgentPlist renders the macOS LaunchAgent plist for `tack daemon run` (DESIGN §6.1):
// KeepAlive.SuccessfulExit=false restarts the daemon after a crash but not after a clean exit.
func launchAgentPlist(exe, cfgPath, logPath string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	writePlistKey := func(k string) {
		b.WriteString("\t<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>\n")
	}
	writePlistString := func(v string) {
		b.WriteString("\t<string>")
		_ = xml.EscapeText(&b, []byte(v))
		b.WriteString("</string>\n")
	}
	writePlistKey("Label")
	writePlistString(launchAgentLabel)
	writePlistKey("ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, arg := range []string{exe, "daemon", "run", "-config", cfgPath} {
		b.WriteString("\t\t<string>")
		_ = xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>\n")
	}
	b.WriteString("\t</array>\n")
	writePlistKey("RunAtLoad")
	b.WriteString("\t<true/>\n")
	writePlistKey("KeepAlive")
	b.WriteString("\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	writePlistKey("StandardOutPath")
	writePlistString(logPath)
	writePlistKey("StandardErrorPath")
	writePlistString(logPath)
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

func daemonInstall(cfgPath, stateDir string, stdout, stderr io.Writer) int {
	plistPath, err := launchAgentPath()
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	logPath := filepath.Join(stateDir, "logs", "daemon.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	data, err := launchAgentPlist(exe, cfgPath, logPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	if err := os.WriteFile(plistPath, data, 0o644); err != nil {
		fmt.Fprintln(stderr, "tack daemon install:", err)
		return exitError
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	// Bootout any prior registration before bootstrapping the updated plist; ignore if not loaded.
	_ = exec.Command("launchctl", "bootout", domain+"/"+launchAgentLabel).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, plistPath).CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "tack daemon install: wrote %s, but launchctl bootstrap failed: %v (%s)\n",
			plistPath, err, strings.TrimSpace(string(out)))
		return exitError
	}
	fmt.Fprintf(stdout, "tack daemon: installed LaunchAgent %s (%s)\n", launchAgentLabel, plistPath)
	return exitOK
}

func daemonUninstall(stdout, stderr io.Writer) int {
	plistPath, err := launchAgentPath()
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon uninstall:", err)
		return exitError
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+launchAgentLabel).Run()
	if err := os.Remove(plistPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stderr, "tack daemon uninstall:", err)
		return exitError
	}
	fmt.Fprintf(stdout, "tack daemon: uninstalled LaunchAgent %s\n", launchAgentLabel)
	return exitOK
}
