// Package trace derives a per-turn span tree and text waterfall from a session's event log
// (docs/design/proposal-cross-layer-trace-2026-11-13.md, T3). It performs no I/O: the log is the truth, and traces are
// computed on demand from proto.Event slices.
package trace
