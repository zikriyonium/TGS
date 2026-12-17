package metrics

import (
	"runtime"
	"time"
)

// RegisterRuntime registers the metrics of the Go process and the build.
func RegisterRuntime(reg *Registry, version, commit, date string) error {
	started := float64(time.Now().Unix())

	build, err := reg.NewGaugeVec("tgs_build_info", "The running build; the value is always 1.", "version", "commit", "date")
	if err != nil {
		return err
	}
	build.With(version, commit, date).Set(1)

	memory := func(pick func(*runtime.MemStats) float64) func() float64 {
		return func() float64 {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return pick(&m)
		}
	}

	gauges := []struct {
		name string
		help string
		fn   func() float64
	}{
		{"go_goroutines", "Goroutines that exist now.", func() float64 { return float64(runtime.NumGoroutine()) }},
		{"go_memstats_alloc_bytes", "Bytes of allocated heap objects.", memory(func(m *runtime.MemStats) float64 { return float64(m.Alloc) })},
		{"go_memstats_heap_inuse_bytes", "Bytes of heap spans in use.", memory(func(m *runtime.MemStats) float64 { return float64(m.HeapInuse) })},
		{"go_memstats_sys_bytes", "Bytes of memory obtained from the system.", memory(func(m *runtime.MemStats) float64 { return float64(m.Sys) })},
		{"process_start_time_seconds", "Start time of the process, in seconds since 1970.", func() float64 { return started }},
	}
	for _, g := range gauges {
		if err := reg.NewGaugeFunc(g.name, g.help, g.fn); err != nil {
			return err
		}
	}

	return reg.NewCounterFunc("go_gc_cycles_total", "Garbage collection cycles that have finished.",
		memory(func(m *runtime.MemStats) float64 { return float64(m.NumGC) }))
}
