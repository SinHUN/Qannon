package system

import (
	"context"
	"os"
	"runtime"
	"sync/atomic"
	"time"
)

type Snapshot struct {
	SampledAt     time.Time `json:"sampledAt"`
	StartedAt     time.Time `json:"startedAt"`
	UptimeSeconds int64     `json:"uptimeSeconds"`
	OS            string    `json:"os"`
	Architecture  string    `json:"architecture"`
	Process       Process   `json:"process"`
	Cgroups       Cgroups   `json:"cgroups"`
}

type Process struct {
	CPUSeconds   *float64 `json:"cpuSeconds,omitempty"`
	CPUPercent   *float64 `json:"cpuPercent,omitempty"`
	MemoryBytes  *uint64  `json:"memoryBytes,omitempty"`
	MemorySource string   `json:"memorySource,omitempty"`
}

type Sampler struct {
	start  time.Time
	latest atomic.Pointer[Snapshot]
}

func NewSampler() *Sampler {
	s := &Sampler{start: time.Now()}
	s.sample(s.start)
	return s
}

func (s *Sampler) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sample(time.Now())
		}
	}
}

func (s *Sampler) Snapshot() Snapshot {
	return *s.latest.Load()
}

func (s *Sampler) sample(now time.Time) {
	process := readProcess()
	if previous := s.latest.Load(); previous != nil {
		process.CPUPercent = cpuPercent(previous.Process.CPUSeconds, process.CPUSeconds, now.Sub(previous.SampledAt))
	}
	snapshot := Snapshot{
		SampledAt: now, StartedAt: s.start, UptimeSeconds: int64(now.Sub(s.start) / time.Second),
		OS: runtime.GOOS, Architecture: runtime.GOARCH, Process: process,
	}
	if runtime.GOOS == "linux" {
		snapshot.Cgroups = readCgroups(os.DirFS("/"))
	}
	s.latest.Store(&snapshot)
}

func cpuPercent(previous, current *float64, elapsed time.Duration) *float64 {
	if previous == nil || current == nil || *current < *previous || elapsed <= 0 {
		return nil
	}
	value := 100 * (*current - *previous) / elapsed.Seconds()
	return &value
}
