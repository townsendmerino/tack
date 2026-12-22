//go:build !darwin

package models

import "testing"

func TestThermalPressureUnsupported(t *testing.T) {
	got, err := ThermalPressure()
	if err != nil || got != ThermalUnknown {
		t.Fatalf("ThermalPressure() = (%v, %v), want (ThermalUnknown, nil)", got, err)
	}
}
