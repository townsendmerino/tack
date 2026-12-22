//go:build darwin

package proc

import (
	"fmt"
	"math"
	"runtime"
	"sync"
	"syscall"

	"github.com/ebitengine/purego"
)

// rusageInfoV4 is RUSAGE_INFO_V4 from <sys/resource.h>.
const rusageInfoV4 = 4

// rusageInfoV4Buf mirrors Darwin's struct rusage_info_v4 (<sys/resource.h>, 296 bytes).
type rusageInfoV4Buf struct {
	UUID                      [16]uint8
	UserTime                  uint64
	SystemTime                uint64
	PkgIdleWkups              uint64
	InterruptWkups            uint64
	Pageins                   uint64
	WiredSize                 uint64
	ResidentSize              uint64
	PhysFootprint             uint64
	ProcStartAbstime          uint64
	ProcExitAbstime           uint64
	ChildUserTime             uint64
	ChildSystemTime           uint64
	ChildPkgIdleWkups         uint64
	ChildInterruptWkups       uint64
	ChildPageins              uint64
	ChildElapsedAbstime       uint64
	DiskioBytesread           uint64
	DiskioByteswritten        uint64
	CPUTimeQoSDefault         uint64
	CPUTimeQoSMaintenance     uint64
	CPUTimeQoSBackground      uint64
	CPUTimeQoSUtility         uint64
	CPUTimeQoSLegacy          uint64
	CPUTimeQoSUserInitiated   uint64
	CPUTimeQoSUserInteractive uint64
	BilledSystemTime          uint64
	ServicedSystemTime        uint64
	LogicalWrites             uint64
	LifetimeMaxPhysFootprint  uint64
	Instructions              uint64
	Cycles                    uint64
	BilledEnergy              uint64
	ServicedEnergy            uint64
	IntervalMaxPhysFootprint  uint64
	RunnableTime              uint64
}

var (
	procPidRusageOnce sync.Once
	procPidRusage     func(pid int32, flavor int32, buf *rusageInfoV4Buf) int32
	darwinErrnoPtr    func() *int32
	procPidRusageErr  error
)

func initProcPidRusage() error {
	procPidRusageOnce.Do(func() {
		lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			procPidRusageErr = err
			return
		}
		fn, err := purego.Dlsym(lib, "proc_pid_rusage")
		if err != nil {
			procPidRusageErr = err
			return
		}
		errFn, err := purego.Dlsym(lib, "__error")
		if err != nil {
			procPidRusageErr = err
			return
		}
		purego.RegisterFunc(&procPidRusage, fn)
		purego.RegisterFunc(&darwinErrnoPtr, errFn)
	})
	if procPidRusageErr != nil {
		return fmt.Errorf("proc: proc_pid_rusage: %w", procPidRusageErr)
	}
	return nil
}

// Footprint reads pid's live physical footprint, lifetime peak physical footprint, and cumulative disk reads via
// Darwin's proc_pid_rusage (RUSAGE_INFO_V4) without cgo. It succeeds for the current process and any same-user child.
func Footprint(pid int) (Usage, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return Usage{}, syscall.EINVAL
	}
	if err := initProcPidRusage(); err != nil {
		return Usage{}, err
	}
	var info rusageInfoV4Buf
	// Keep proc_pid_rusage and __error on the same OS thread so libc's thread-local errno matches this call.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r := procPidRusage(int32(pid), rusageInfoV4, &info); r != 0 {
		if p := darwinErrnoPtr(); p != nil && *p != 0 {
			return Usage{}, syscall.Errno(*p)
		}
		return Usage{}, fmt.Errorf("proc: proc_pid_rusage(%d) returned %d", pid, r)
	}
	return Usage{
		PhysFootprint: info.PhysFootprint,
		LifetimeMax:   info.LifetimeMaxPhysFootprint,
		DiskReadBytes: info.DiskioBytesread,
	}, nil
}
