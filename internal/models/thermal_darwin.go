//go:build darwin

package models

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

// thermalPressureKey is Darwin's kOSThermalNotificationPressureLevelName (<libkern/OSThermalNotification.h>).
const thermalPressureKey = "com.apple.system.thermalpressurelevel"

var (
	notifyOnce          sync.Once
	notifyRegisterCheck func(name string, outToken *int32) uint32
	notifyGetState      func(token int32, state64 *uint64) uint32
	notifyCancel        func(token int32) uint32
	notifyErr           error
)

func initDarwinNotify() error {
	notifyOnce.Do(func() {
		lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			notifyErr = err
			return
		}
		reg, err := purego.Dlsym(lib, "notify_register_check")
		if err != nil {
			notifyErr = err
			return
		}
		get, err := purego.Dlsym(lib, "notify_get_state")
		if err != nil {
			notifyErr = err
			return
		}
		cancel, err := purego.Dlsym(lib, "notify_cancel")
		if err != nil {
			notifyErr = err
			return
		}
		purego.RegisterFunc(&notifyRegisterCheck, reg)
		purego.RegisterFunc(&notifyGetState, get)
		purego.RegisterFunc(&notifyCancel, cancel)
	})
	if notifyErr != nil {
		return fmt.Errorf("models: darwin notify: %w", notifyErr)
	}
	return nil
}

// ThermalPressure reads macOS's live thermal-pressure level via notify(3) on com.apple.system.thermalpressurelevel
// without cgo.
func ThermalPressure() (Thermal, error) {
	if err := initDarwinNotify(); err != nil {
		return ThermalUnknown, err
	}
	var token int32
	if st := notifyRegisterCheck(thermalPressureKey, &token); st != 0 {
		return ThermalUnknown, fmt.Errorf("models: notify_register_check(%s) status %d", thermalPressureKey, st)
	}
	defer notifyCancel(token)
	var state uint64
	if st := notifyGetState(token, &state); st != 0 {
		return ThermalUnknown, fmt.Errorf("models: notify_get_state(%s) status %d", thermalPressureKey, st)
	}
	return thermalFromDarwin(state), nil
}

// thermalFromDarwin maps macOS OSThermalPressureLevel (<libkern/OSThermalNotification.h>, TARGET_OS_OSX) to Thermal.
func thermalFromDarwin(state uint64) Thermal {
	switch state {
	case 0:
		return ThermalNominal
	case 1:
		return ThermalModerate
	case 2:
		return ThermalHeavy
	case 3:
		return ThermalTrapping
	case 4:
		return ThermalSleeping
	default:
		return ThermalUnknown
	}
}
