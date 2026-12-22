// Package proc reads what tack needs to know about a process by pid: when it started, so a record naming a pid can
// be told from a later process that reused it, whether it still runs, and (on Darwin) its live physical memory
// footprint and disk reads via proc_pid_rusage. The daemon's holder record, the supervised goinfer child's record, and
// G4's footprint checks rely on it.
package proc
