//go:build darwin

package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"unsafe"
)

// TestRusageInfoV4Layout pins rusageInfoV4Buf's size and key field offsets against Darwin's <sys/resource.h>
// struct rusage_info_v4 so a struct edit cannot silently misread kernel bytes.
func TestRusageInfoV4Layout(t *testing.T) {
	var b rusageInfoV4Buf
	if got := unsafe.Sizeof(b); got != 296 {
		t.Fatalf("sizeof(rusageInfoV4Buf) = %d, want 296", got)
	}
	for _, c := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"PhysFootprint", unsafe.Offsetof(b.PhysFootprint), 72},
		{"DiskioBytesread", unsafe.Offsetof(b.DiskioBytesread), 144},
		{"LifetimeMaxPhysFootprint", unsafe.Offsetof(b.LifetimeMaxPhysFootprint), 240},
	} {
		if c.got != c.want {
			t.Errorf("offsetof(%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

// TestFootprintSelfAndChild verifies proc_pid_rusage via purego on the current process, on a live child process, on an
// invalid pid (EINVAL), and on a reaped pid (ESRCH).
func TestFootprintSelfAndChild(t *testing.T) {
	self, err := Footprint(os.Getpid())
	if err != nil {
		t.Fatalf("Footprint(self): %v", err)
	}
	// XNU reads phys_footprint and lifetime_max separately from the task ledger, so a growing process can transiently
	// report PhysFootprint a page ahead of LifetimeMax; assert both are populated (> 0).
	if self.PhysFootprint == 0 || self.LifetimeMax == 0 {
		t.Fatalf("Footprint(self) = %+v; want PhysFootprint > 0 and LifetimeMax > 0", self)
	}

	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	childPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	child, err := Footprint(childPID)
	if err != nil {
		t.Fatalf("Footprint(child %d): %v", childPID, err)
	}
	if child.PhysFootprint == 0 || child.LifetimeMax == 0 {
		t.Fatalf("Footprint(child %d) = %+v; want PhysFootprint > 0 and LifetimeMax > 0", childPID, child)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := Footprint(childPID); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("Footprint(reaped %d) err = %v, want ESRCH", childPID, err)
	}
	if _, err := Footprint(0); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("Footprint(0) err = %v, want EINVAL", err)
	}
	if _, err := Footprint(-1); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("Footprint(-1) err = %v, want EINVAL", err)
	}
}
