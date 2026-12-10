package metrics

import (
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nodeSeriesState struct {
	rng     *rand.Rand
	cpuWalk float64
	memWalk float64
	phase   float64
}

// SyntheticSource generates smooth, natural per-node host metric time series
// using diurnal sine waves and bounded random walks.
type SyntheticSource struct {
	seed      int64
	spikeNode string

	mu    sync.Mutex
	nodes map[string]*nodeSeriesState
}

// NewSyntheticSource constructs a deterministic synthetic metric generator.
// spikeNode may be a hostname (e.g. "sim-node-001") or 1-based index ("1").
func NewSyntheticSource(seed int64, spikeNode string) *SyntheticSource {
	return &SyntheticSource{
		seed:      seed,
		spikeNode: strings.TrimSpace(spikeNode),
		nodes:     make(map[string]*nodeSeriesState),
	}
}

// Sample returns the next synthetic HostSample for nodeName at time now.
func (s *SyntheticSource) Sample(nodeName string, now time.Time) (HostSample, bool) {
	s.mu.Lock()
	st, ok := s.nodes[nodeName]
	if !ok {
		nodeSeed := s.seed ^ hashNodeName(nodeName)
		rng := rand.New(rand.NewSource(nodeSeed)) //nolint:gosec // Non-cryptographic simulation series.
		st = &nodeSeriesState{
			rng:     rng,
			cpuWalk: 0.20 + rng.Float64()*0.30,
			memWalk: 0.35 + rng.Float64()*0.30,
			phase:   rng.Float64() * 2 * math.Pi,
		}
		s.nodes[nodeName] = st
	}

	// Bounded random walk + diurnal sine wave.
	st.cpuWalk = clamp01(st.cpuWalk + st.rng.NormFloat64()*0.025)
	st.memWalk = clamp01(st.memWalk + st.rng.NormFloat64()*0.012)
	diurnal := 0.08 * math.Sin(float64(now.Unix())/180.0+st.phase)
	cpu := clamp01(st.cpuWalk + diurnal)
	mem := clamp01(st.memWalk + diurnal*0.4)
	diskIO := math.Max(0, 128_000+cpu*1_800_000+st.rng.NormFloat64()*35_000)
	s.mu.Unlock()

	if s.isSpikeTarget(nodeName) {
		cpu = 0.96
	}

	return HostSample{
		CPUUtilization:    cpu,
		MemoryUtilization: mem,
		DiskIOBytesPerSec: diskIO,
	}, true
}

func (s *SyntheticSource) isSpikeTarget(nodeName string) bool {
	if s.spikeNode == "" {
		return false
	}
	if strings.EqualFold(s.spikeNode, nodeName) {
		return true
	}
	if idx, err := strconv.Atoi(s.spikeNode); err == nil && idx > 0 {
		return strings.EqualFold(fmt.Sprintf("sim-node-%03d", idx), nodeName)
	}
	return false
}

func hashNodeName(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return int64(h.Sum64()) //nolint:gosec // Hash bits used purely as RNG seed.
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
