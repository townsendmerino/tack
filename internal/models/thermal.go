package models

// Thermal is macOS's thermal-pressure level from Darwin's com.apple.system.thermalpressurelevel notification
// (OSThermalPressureLevel in <libkern/OSThermalNotification.h>). G4's Mac soak harness records it alongside
// MemoryPressure and proc.Footprint to distinguish thermal throttling from KV or memory regressions (DESIGN §8.1).
type Thermal int

const (
	ThermalUnknown Thermal = iota
	ThermalNominal
	ThermalModerate
	ThermalHeavy
	ThermalTrapping
	ThermalSleeping
)

func (t Thermal) String() string {
	switch t {
	case ThermalNominal:
		return "nominal"
	case ThermalModerate:
		return "moderate"
	case ThermalHeavy:
		return "heavy"
	case ThermalTrapping:
		return "trapping"
	case ThermalSleeping:
		return "sleeping"
	default:
		return "unknown"
	}
}
