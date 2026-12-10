// Package metrics provides pluggable metric sources, remote config parsing,
// and an OTLP/HTTP protobuf emitter for simulated Agents.
package metrics

import "time"

// HostSample represents one point-in-time host telemetry observation.
type HostSample struct {
	CPUUtilization    float64 // [0.0, 1.0] -> system.cpu.utilization
	MemoryUtilization float64 // [0.0, 1.0] -> system.memory.utilization
	DiskIOBytesPerSec float64 // >= 0       -> system.disk.io
}

// MetricSource produces host metric samples for a simulated node at time now.
// Alternative implementations (such as Alibaba CSV trace replay) can satisfy
// this interface without modifying the OTLP emitter or agent state machine.
type MetricSource interface {
	Sample(nodeName string, now time.Time) (HostSample, bool)
}
