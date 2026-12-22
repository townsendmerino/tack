package proc

import "errors"

// ErrFootprintUnsupported is returned by Footprint on platforms without a live physical-footprint query.
var ErrFootprintUnsupported = errors.New("proc: reading a process's physical footprint is not supported on this platform")

// Usage is a live process's memory footprint and cumulative disk reads. On Darwin these come from proc_pid_rusage
// (rusage_info_v4), so PhysFootprint does not invert under memory pressure as RSS does (DESIGN §8.1).
type Usage struct {
	PhysFootprint uint64 // live physical footprint in bytes (ri_phys_footprint)
	LifetimeMax   uint64 // lifetime peak physical footprint in bytes (ri_lifetime_max_phys_footprint)
	DiskReadBytes uint64 // cumulative bytes read from disk (ri_diskio_bytesread)
}
