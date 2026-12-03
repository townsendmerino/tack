package eval

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestASharedHoldIsALoader: a shared hold behaves as timing_lock.py's loader. Loaders hold together, a timed run is
// refused naming them, a check (a day tool) is not refused, and once every loader has released, a timed run takes
// the lock. A loader is refused while a timed run holds it, naming the run.
func TestASharedHoldIsALoader(t *testing.T) {
	t.Setenv(tokenEnv, "")
	path := filepath.Join(t.TempDir(), "lock")
	a, err := AcquireSharedTimingLock(path, "loader a")
	if err != nil || a.Inherited {
		t.Fatalf("first loader: %v %+v", err, a)
	}
	os.Unsetenv(tokenEnv) // the second loader is another process
	b, err := AcquireSharedTimingLock(path, "loader b")
	if err != nil || b.Inherited {
		t.Fatalf("second loader beside the first: %v %+v", err, b)
	}
	os.Unsetenv(tokenEnv)
	var held *HeldError
	if _, err := AcquireTimingLock(path, "a timed run"); !errors.As(err, &held) ||
		!strings.Contains(held.Holder, "2 loader(s)") || !strings.Contains(held.Holder, "loader a") || !strings.Contains(held.Holder, "loader b") {
		t.Fatalf("a timed run under two loaders: %v; want refused, naming both", err)
	}
	if err := CheckTimingLock(path); err != nil {
		t.Fatalf("a check under loaders: %v; loaders do not hold it against a check", err)
	}
	a.Release()
	if _, err := AcquireTimingLock(path, "a timed run"); !errors.As(err, &held) || !strings.Contains(held.Holder, "loader b") {
		t.Fatalf("a timed run under one loader: %v; want refused, naming it", err)
	}
	b.Release()
	b.Release() // a second release is harmless
	run, err := AcquireTimingLock(path, "a timed run")
	if err != nil {
		t.Fatalf("a timed run once the loaders released: %v", err)
	}
	defer run.Release()
	os.Setenv(tokenEnv, "someone-else")
	if _, err := AcquireSharedTimingLock(path, "a late loader"); !errors.As(err, &held) || !strings.Contains(held.Holder, "a timed run") {
		t.Fatalf("a loader under a timed run: %v; want refused, naming the run", err)
	}
}

// TestASharedHoldWritesTheRecordTimingLockPyReads: the loader's record is <lock>.shared/<token>.json, with a token
// starting "sh-" and the fields timing_lock.py's describe and shared_holders read, mode "shared"; the token is
// exported for children, and a release removes the record and unsets the token.
func TestASharedHoldWritesTheRecordTimingLockPyReads(t *testing.T) {
	t.Setenv(tokenEnv, "")
	path := filepath.Join(t.TempDir(), "lock")
	before := time.Now().Truncate(time.Second) // start is to the second
	l, err := AcquireSharedTimingLock(path, "tack serve: q")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	tok := os.Getenv(tokenEnv)
	if !strings.HasPrefix(tok, "sh-") {
		t.Fatalf("the exported token %q; want it to start sh-", tok)
	}
	b, err := os.ReadFile(filepath.Join(path+".shared", tok+".json"))
	if err != nil {
		t.Fatalf("the loader's record: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if rec["pid"] != float64(os.Getpid()) || rec["host"] != host || rec["label"] != "tack serve: q" || rec["token"] != tok ||
		rec["mode"] != "shared" || rec["cmd"] == "" {
		t.Fatalf("the record %s", b)
	}
	// The form datetime.isoformat writes and every fromisoformat reads: a numeric offset, never Z, and no fraction, which
	// Parse would let through and Format does not give back.
	const isoformat = "2006-01-02T15:04:05-07:00"
	start, _ := rec["start"].(string)
	at, err := time.Parse(isoformat, start)
	if err != nil || at.Format(isoformat) != start || at.Before(before) || at.After(after) {
		t.Fatalf("start %q (%v); want the time of the hold, between %s and %s, as isoformat writes it", start, err, before, after)
	}
	if inh, err := AcquireSharedTimingLock(path, "a child"); err != nil || !inh.Inherited {
		t.Fatalf("a loader's child: %v %+v; want it to inherit the hold", err, inh)
	}
	l.Release()
	if left, _ := filepath.Glob(filepath.Join(path+".shared", "*")); len(left) != 0 || os.Getenv(tokenEnv) != "" {
		t.Fatalf("after release: files %v, token %q; want none", left, os.Getenv(tokenEnv))
	}
}

// TestACrashedLoaderLeavesNoHold: a loader killed with SIGKILL, which runs no release, leaves no hold, even with a child
// of its still running (as goinfer-serve outlives a killed tack serve until its own idle exit). The kernel drops the
// loader's flock, and the child never had the descriptor, so a timed run takes the lock; the record the loader left is
// removed by the next reader, which finds its pid gone.
func TestACrashedLoaderLeavesNoHold(t *testing.T) {
	t.Setenv(tokenEnv, "")
	path := filepath.Join(t.TempDir(), "lock")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "TACK_TEST_SHARED_HOLD="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	var child int
	if _, err := fmt.Sscanf(line, "held %d\n", &child); err != nil {
		cmd.Process.Kill()
		t.Fatalf("the loader said %q; want held and its child's pid", line)
	}
	defer syscall.Kill(child, syscall.SIGKILL)
	var held *HeldError
	if _, err := AcquireTimingLock(path, "a timed run"); !errors.As(err, &held) || !strings.Contains(held.Holder, "a loader that will crash") {
		t.Fatalf("a timed run while the loader lives: %v; want refused, naming it", err)
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("the loader's child is gone (%v); the test needs it running", err)
	}
	if left, _ := filepath.Glob(filepath.Join(path+".shared", "*.json")); len(left) != 1 {
		t.Fatalf("records after the crash: %v; want the one it left", left)
	}
	run, err := AcquireTimingLock(path, "a timed run")
	if err != nil {
		t.Fatalf("a timed run after the loader crashed: %v; want the lock", err)
	}
	run.Release()
	if h := sharedHolders(path); len(h) != 0 {
		t.Fatalf("loaders after the crash: %+v; want none", h)
	}
	if left, _ := filepath.Glob(filepath.Join(path+".shared", "*.json")); len(left) != 0 {
		t.Fatalf("records after a reader: %v; want the dead loader's removed", left)
	}
}

// TestALockFaultIsNotAHeldLock: an empty path, and a loaders' directory that is a file, are errors of their own, never a
// *HeldError (which callers read as a timed run). A loader that cannot write its record holds nothing afterwards.
func TestALockFaultIsNotAHeldLock(t *testing.T) {
	t.Setenv(tokenEnv, "")
	for name, err := range map[string]error{
		"timed":  func() error { _, err := AcquireTimingLock("", "x"); return err }(),
		"shared": func() error { _, err := AcquireSharedTimingLock("", "x"); return err }(),
		"check":  CheckTimingLock(""),
	} {
		if _, held := errors.AsType[*HeldError](err); err == nil || held || !strings.Contains(err.Error(), "no lock file is named") {
			t.Errorf("%s with an empty path: %v; want an error naming it, not a held lock", name, err)
		}
	}
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path+".shared", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := AcquireSharedTimingLock(path, "x")
	if _, held := errors.AsType[*HeldError](err); err == nil || held || !strings.Contains(err.Error(), "writing the loader's record") {
		t.Fatalf("a loader whose record cannot be written: %v; want that error, not a held lock", err)
	}
	if os.Getenv(tokenEnv) != "" {
		t.Fatal("the failed loader exported a token")
	}
	run, err := AcquireTimingLock(path, "a timed run")
	if err != nil {
		t.Fatalf("a timed run after the failed loader: %v; want the lock (no hold left)", err)
	}
	run.Release()
}

// TestReleaseTwiceTouchesNothing: a second Release returns nil and leaves alone what is no longer its lock's: another
// loader's record, hold and exported token, and another timed run's lock. Released from several goroutines at once,
// a lock is released once (run with -race).
func TestReleaseTwiceTouchesNothing(t *testing.T) {
	t.Setenv(tokenEnv, "")
	path := filepath.Join(t.TempDir(), "lock")
	a, err := AcquireSharedTimingLock(path, "loader a")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Release(); err != nil {
		t.Fatalf("the first release: %v", err)
	}
	b, err := AcquireSharedTimingLock(path, "loader b")
	if err != nil {
		t.Fatal(err)
	}
	tokB := os.Getenv(tokenEnv)
	if err := a.Release(); err != nil {
		t.Fatalf("a second release: %v; want nil", err)
	}
	if h := sharedHolders(path); len(h) != 1 || h[0].Label != "loader b" || os.Getenv(tokenEnv) != tokB {
		t.Fatalf("after a's second release: loaders %+v, token %q; want b's record and token untouched", h, os.Getenv(tokenEnv))
	}
	os.Unsetenv(tokenEnv)
	var held *HeldError
	if _, err := AcquireTimingLock(path, "a timed run"); !errors.As(err, &held) {
		t.Fatalf("a timed run after a's second release: %v; want refused, b still holding", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- b.Release() })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a concurrent release: %v; want nil", err)
		}
	}
	r, err := AcquireTimingLock(path, "run r")
	if err != nil {
		t.Fatal(err)
	}
	r.Release()
	r2, err := AcquireTimingLock(path, "run r2")
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Release()
	if err := r.Release(); err != nil {
		t.Fatalf("a timed run's second release: %v; want nil", err)
	}
	os.Setenv(tokenEnv, "someone-else")
	if _, err := AcquireTimingLock(path, "a third run"); !errors.As(err, &held) || !strings.Contains(held.Holder, "run r2") {
		t.Fatalf("after r's second release: %v; want r2 still holding", err)
	}
}
