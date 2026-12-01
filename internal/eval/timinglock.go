package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The timing lock is goinfer's (scripts/timing_lock.py): one timed run per box. A timed run holds an exclusive flock on
// ~/.goinfer-timing.lock and writes a holder record with a token; it exports the token as GOINFER_TIMING_LOCK, and a
// child that finds its own token in the record proceeds under its parent's lock. A night.py job holds it for its
// whole command, so `tack eval models` run by night.py inherits it.
//
// A loader, work that adds load without timing anything, holds the same file shared (timing_lock.py's `run --shared`):
// loaders run together, a timed run waits for every one, and no loader starts under a timed run. Each loader's record
// is a file of its own in <lock>.shared/, named by its token, which starts "sh-"; the lock file holds only the timed
// run's record. The kernel drops a flock when its holder exits or dies, so a hold can never outlive its process; a
// record a dead loader left behind is removed by the next reader that finds its pid gone (sharedHolders).
//
// Reading GOINFER_TIMING_LOCK is that protocol's, not a tack setting: it is how a holder's children are recognised.

// TimingLockPath is goinfer's lock file.
func TimingLockPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".goinfer-timing.lock"), nil
}

const (
	tokenEnv     = "GOINFER_TIMING_LOCK"
	sharedPrefix = "sh-" // a loader's token starts with it
)

// sharedDir is where loaders keep their records.
func sharedDir(path string) string { return path + ".shared" }

// TimingLock is a held (or inherited) lock.
type TimingLock struct {
	mu        sync.Mutex // serializes Release
	f         *os.File   // nil once released, and for an inherited lock
	token     string
	record    string // a loader's record file, removed on release; "" for a timed run
	Inherited bool
}

// Release drops the lock, removing a loader's record first. An inherited lock is the parent's to drop. Only the first
// call does anything, even from several goroutines at once; later calls return nil and touch nothing, so they cannot
// remove a record, unlock a file or unset a token that is no longer this lock's.
func (l *TimingLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	if l.record != "" {
		_ = os.Remove(l.record)
	}
	err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	l.f.Close()
	if os.Getenv(tokenEnv) == l.token {
		os.Unsetenv(tokenEnv)
	}
	l.f = nil
	return err
}

// HeldError names the run holding the lock, or the loaders a timed run would wait for.
type HeldError struct{ Holder string }

func (e *HeldError) Error() string { return "the timing lock is held by " + e.Holder }

type holderRecord struct {
	PID   int    `json:"pid"`
	Host  string `json:"host"`
	Label string `json:"label"`
	Token string `json:"token"`
	Mode  string `json:"mode,omitempty"` // "exclusive" or "shared"; absent in a record written before loaders existed
	Cmd   string `json:"cmd"`
	Start string `json:"start"`
}

// AcquireTimingLock takes the lock at path for a timed run, or inherits it from a parent holding it. It never waits:
// another holder is a *HeldError naming it, or naming every loader when loaders hold it shared.
func AcquireTimingLock(path, label string) (*TimingLock, error) {
	f, err := openLock(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		h := readHolder(path)
		if mine := os.Getenv(tokenEnv); mine != "" && h.Token == mine {
			return &TimingLock{Inherited: true}, nil
		}
		if loaders := sharedHolders(path); len(loaders) > 0 {
			names := make([]string, len(loaders))
			for i, l := range loaders {
				names[i] = describe(l)
			}
			return nil, &HeldError{Holder: fmt.Sprintf("%d loader(s) holding it shared, and a timed run waits for every one: %s",
				len(loaders), strings.Join(names, "; "))}
		}
		return nil, &HeldError{Holder: describe(h)}
	}
	rec, tok := newRecord(label, "", "exclusive")
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt(append(rec, '\n'), 0)
		_ = f.Sync()
	}
	os.Setenv(tokenEnv, tok) // children (goinfer-serve check, a nested harness) inherit it
	return &TimingLock{f: f, token: tok}, nil
}

// AcquireSharedTimingLock takes the lock at path shared, as a loader (timing_lock.py's acquire(shared=True)), or
// inherits a hold from a parent: a loader's child under its parent's token, or a child of the timed run holding the
// lock. It never waits: a timed run holding the lock is a *HeldError naming it. The loader's record is written to
// <path>.shared/<token>.json, through a temporary file and a rename, so a reader never sees half of it.
func AcquireSharedTimingLock(path, label string) (*TimingLock, error) {
	mine := os.Getenv(tokenEnv)
	if strings.HasPrefix(mine, sharedPrefix) && slices.ContainsFunc(sharedHolders(path), func(h holderRecord) bool { return h.Token == mine }) {
		return &TimingLock{Inherited: true}, nil
	}
	f, err := openLock(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		h := readHolder(path)
		if mine != "" && h.Token == mine {
			return &TimingLock{Inherited: true}, nil
		}
		return nil, &HeldError{Holder: describe(h)}
	}
	rec, tok := newRecord(label, sharedPrefix, "shared")
	dir := sharedDir(path)
	file := filepath.Join(dir, tok+".json")
	tmp := filepath.Join(dir, "."+tok+".tmp")
	err = os.Mkdir(dir, 0o777)
	if err == nil || errors.Is(err, os.ErrExist) {
		if err = os.WriteFile(tmp, append(rec, '\n'), 0o644); err == nil {
			err = os.Rename(tmp, file)
		}
	}
	if err != nil { // a hold nobody can name would make a timed run wait on an unknown loader
		os.Remove(tmp)
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, fmt.Errorf("timing lock: writing the loader's record: %w", err)
	}
	os.Setenv(tokenEnv, tok) // children inherit the hold
	return &TimingLock{f: f, token: tok, record: file}, nil
}

// newRecord is a holder record for this process, and its token: the prefix, the pid and the time in nanoseconds, as
// timing_lock.py makes it. start is the local time to the second with its offset, as Python's isoformat writes it.
func newRecord(label, prefix, mode string) ([]byte, string) {
	host, _ := os.Hostname()
	now := time.Now()
	tok := fmt.Sprintf("%s%d-%d", prefix, os.Getpid(), now.UnixNano())
	rec, _ := json.Marshal(holderRecord{PID: os.Getpid(), Host: host, Label: label, Token: tok, Mode: mode,
		Cmd: strings.Join(os.Args, " "), Start: now.Format("2006-01-02T15:04:05-07:00")})
	return rec, tok
}

// CheckTimingLock is for a day tool that loads the box without timing anything (the fit check): it reports a
// *HeldError when a timed run other than this process's own parent holds the lock, so the tool does not disturb it.
// Loaders do not hold it against a check.
func CheckTimingLock(path string) error {
	f, err := openLock(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		h := readHolder(path)
		if mine := os.Getenv(tokenEnv); mine != "" && h.Token == mine {
			return nil
		}
		return &HeldError{Holder: describe(h)}
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// sharedHolders is the records of the loaders holding the lock at path shared, oldest first. A record whose pid is gone
// on this host is removed, as timing_lock.py's shared_holders removes it: the kernel dropped that process's flock when
// it exited. A record from another host, or with no pid, is kept.
func sharedHolders(path string) []holderRecord {
	files, _ := filepath.Glob(filepath.Join(sharedDir(path), "*.json"))
	host, _ := os.Hostname()
	var out []holderRecord
	for _, file := range files {
		var h holderRecord
		b, err := os.ReadFile(file)
		if err != nil || json.Unmarshal(b, &h) != nil {
			continue
		}
		if h.PID > 0 && (h.Host == "" || h.Host == host) && !pidAlive(h.PID) {
			_ = os.Remove(file)
			continue
		}
		out = append(out, h)
	}
	slices.SortStableFunc(out, func(a, b holderRecord) int { return strings.Compare(a.Start, b.Start) })
	return out
}

// pidAlive reports whether a process with this pid exists here; one we may not signal still exists.
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readHolder(path string) holderRecord {
	var h holderRecord
	b, _ := os.ReadFile(path)
	_ = json.Unmarshal(b, &h)
	return h
}

func describe(h holderRecord) string {
	if h.PID == 0 {
		return "an unknown run (no holder record)"
	}
	return fmt.Sprintf("pid %d on %s since %s (%s): %s", h.PID, h.Host, h.Start, h.Label, h.Cmd)
}

// openLock opens the lock file at path, making it if it is missing, as timing_lock.py does. An empty path is an error
// of its own: it names no lock, and must not read as a run holding one.
func openLock(path string) (*os.File, error) {
	if path == "" {
		return nil, errors.New("timing lock: no lock file is named (an empty path)")
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}
