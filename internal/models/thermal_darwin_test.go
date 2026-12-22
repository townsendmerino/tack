//go:build darwin

package models

import "testing"

func TestThermalPressureLive(t *testing.T) {
	got, err := ThermalPressure()
	if err != nil {
		t.Fatalf("ThermalPressure(): %v", err)
	}
	if got == ThermalUnknown {
		t.Fatalf("ThermalPressure() = %v, want a known macOS thermal level", got)
	}
}

func TestThermalFromDarwin(t *testing.T) {
	for _, tc := range []struct {
		raw  uint64
		want Thermal
		str  string
	}{
		{0, ThermalNominal, "nominal"},
		{1, ThermalModerate, "moderate"},
		{2, ThermalHeavy, "heavy"},
		{3, ThermalTrapping, "trapping"},
		{4, ThermalSleeping, "sleeping"},
		{99, ThermalUnknown, "unknown"},
	} {
		got := thermalFromDarwin(tc.raw)
		if got != tc.want || got.String() != tc.str {
			t.Errorf("thermalFromDarwin(%d) = %v (%q), want %v (%q)", tc.raw, got, got.String(), tc.want, tc.str)
		}
	}
}
