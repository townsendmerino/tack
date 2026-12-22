//go:build !darwin

package models

// ThermalPressure is unknown off macOS: the thermal guard is for the Mac soak harness (DESIGN §8.1).
func ThermalPressure() (Thermal, error) { return ThermalUnknown, nil }
