//go:build !darwin

package proc

import (
	"errors"
	"os"
	"testing"
)

func TestFootprintUnsupported(t *testing.T) {
	if _, err := Footprint(os.Getpid()); !errors.Is(err, ErrFootprintUnsupported) {
		t.Fatalf("Footprint(self) = %v, want ErrFootprintUnsupported", err)
	}
}
