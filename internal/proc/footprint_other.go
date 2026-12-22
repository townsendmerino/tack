//go:build !darwin

package proc

// Footprint is implemented on Darwin (footprint_darwin.go); other platforms return ErrFootprintUnsupported.
func Footprint(int) (Usage, error) {
	return Usage{}, ErrFootprintUnsupported
}
