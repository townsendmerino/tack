package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestServersList: lists every configured server sorted by name, marking the main server and showing kind, model,
// target and notes.
func TestServersList(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "qwen.gguf")
	if err := os.WriteFile(model, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	body := fmt.Sprintf(`main = "nobara"
state_dir = %q

[servers.mac]
kind = "goinfer-child"
binary = "/usr/local/bin/goinfer-serve"
model_path = %q
model = "qwen3-8b"
ctx = 16384
fallback = "nobara"

[servers.nobara]
kind = "goinfer-remote"
url = "http://nobara.tail:8080"
model = "qwen3.6-35b"
on_demand = true
`, filepath.Join(dir, "state"), model)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"servers", "list", "-config", cfg}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	out := stdout.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[1], "mac") || !strings.Contains(lines[1], "goinfer-child") || !strings.Contains(lines[1], "ctx 16384") || !strings.Contains(lines[1], "fallback=nobara") {
		t.Errorf("mac row unexpected: %q", lines[1])
	}
	if !strings.Contains(lines[2], "nobara") || !strings.Contains(lines[2], "main") || !strings.Contains(lines[2], "http://nobara.tail:8080") || !strings.Contains(lines[2], "on-demand") {
		t.Errorf("nobara row unexpected: %q", lines[2])
	}

	// Bad subcommand -> usage error.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"servers", "bogus"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("bad subcommand exit %d, want %d", code, exitUsage)
	}
}

// TestServersAdd: appends a validated server to config.toml, rejects duplicates, bad names, and invalid configs
// without modifying the existing file.
func TestServersAdd(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:8080")
	orig, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	// Invalid config (missing -url for remote) leaves file untouched.
	if code := dispatch([]string{"servers", "add", "-config", cfg, "-kind", "goinfer-remote", "nobara"}, &stdout, &stderr); code != exitError {
		t.Fatalf("missing url: exit %d, want %d", code, exitError)
	}
	if after, _ := os.ReadFile(cfg); !bytes.Equal(after, orig) {
		t.Fatal("failed add modified config file")
	}

	// Duplicate name fails loudly.
	stderr.Reset()
	if code := dispatch([]string{"servers", "add", "-config", cfg, "-kind", "goinfer-remote", "-url", "http://127.0.0.1:9090", "local"}, &stdout, &stderr); code != exitError || !strings.Contains(stderr.String(), "already exists") {
		t.Fatalf("duplicate: exit %d, stderr=%q", code, stderr.String())
	}

	// Valid add succeeds and appears in `tack servers list`.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"servers", "add", "-config", cfg, "-kind", "openai-remote", "-url", "http://127.0.0.1:11434", "-model", "qwen3-8b", "ollama"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("add: exit %d, stderr=%s", code, stderr.String())
	}
	stdout.Reset()
	if code := dispatch([]string{"servers", "list", "-config", cfg}, &stdout, &stderr); code != exitOK {
		t.Fatalf("list after add: exit %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ollama") || !strings.Contains(stdout.String(), "openai-remote") || !strings.Contains(stdout.String(), "qwen3-8b") {
		t.Fatalf("added server missing from list:\n%s", stdout.String())
	}
}

// TestDaemonLogs: prints the trailing N lines of logs/daemon.log, all lines when -n 0, and errors cleanly when no log
// file exists yet or -n is negative.
func TestDaemonLogs(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Missing log file -> exitError with clear message.
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"daemon", "logs", "-config", cfg}, &stdout, &stderr); code != exitError || !strings.Contains(stderr.String(), "no log file") {
		t.Fatalf("missing log: exit %d, stderr=%q", code, stderr.String())
	}

	// Negative -n -> exitUsage.
	stderr.Reset()
	if code := dispatch([]string{"daemon", "logs", "-n", "-1", "-config", cfg}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("negative -n: exit %d, want %d", code, exitUsage)
	}

	// Write 5 lines and test -n 2 and -n 0.
	logPath := filepath.Join(stateDir, "logs", "daemon.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	content := "line 1\nline 2\nline 3\nline 4\nline 5\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"daemon", "logs", "-n", "2", "-config", cfg}, &stdout, &stderr); code != exitOK {
		t.Fatalf("tail 2: exit %d, stderr=%q", code, stderr.String())
	}
	if stdout.String() != "line 4\nline 5\n" {
		t.Fatalf("tail 2 got %q, want %q", stdout.String(), "line 4\nline 5\n")
	}

	stdout.Reset()
	if code := dispatch([]string{"daemon", "logs", "-n", "0", "-config", cfg}, &stdout, &stderr); code != exitOK {
		t.Fatalf("all: exit %d, stderr=%q", code, stderr.String())
	}
	if stdout.String() != content {
		t.Fatalf("all got %q, want %q", stdout.String(), content)
	}
}
