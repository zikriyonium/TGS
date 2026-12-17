package postgres

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/metrics"
)

// PoolStats is what the metrics report about a connection pool.
type PoolStats struct {
	Acquired         int32
	Idle             int32
	Total            int32
	Max              int32
	Acquires         int64
	EmptyAcquires    int64
	CanceledAcquires int64
	AcquireWait      time.Duration
}

// PoolStatsOf returns a function that reads the statistics of pool.
func PoolStatsOf(pool *pgxpool.Pool) func() PoolStats {
	return func() PoolStats {
		s := pool.Stat()
		return PoolStats{
			Acquired:         s.AcquiredConns(),
			Idle:             s.IdleConns(),
			Total:            s.TotalConns(),
			Max:              s.MaxConns(),
			Acquires:         s.AcquireCount(),
			EmptyAcquires:    s.EmptyAcquireCount(),
			CanceledAcquires: s.CanceledAcquireCount(),
			AcquireWait:      s.AcquireDuration(),
		}
	}
}

// RegisterPoolMetrics registers the metrics of a connection pool. stats is
// usually PoolStatsOf(pool).
func RegisterPoolMetrics(reg *metrics.Registry, stats func() PoolStats) error {
	err := reg.NewFuncVec("tgs_db_pool_connections", "Database connections by state.", metrics.TypeGauge, []string{"state"},
		func() []metrics.FuncSample {
			s := stats()
			return []metrics.FuncSample{
				{Values: []string{"acquired"}, Value: float64(s.Acquired)},
				{Values: []string{"idle"}, Value: float64(s.Idle)},
				{Values: []string{"total"}, Value: float64(s.Total)},
				{Values: []string{"max"}, Value: float64(s.Max)},
			}
		})
	if err != nil {
		return err
	}

	counters := []struct {
		name  string
		help  string
		value func(PoolStats) float64
	}{
		{"tgs_db_pool_acquires_total", "Connections taken from the pool.", func(s PoolStats) float64 { return float64(s.Acquires) }},
		{"tgs_db_pool_empty_acquires_total", "Times a connection had to be waited for because the pool was empty.", func(s PoolStats) float64 { return float64(s.EmptyAcquires) }},
		{"tgs_db_pool_canceled_acquires_total", "Times taking a connection was cancelled while waiting.", func(s PoolStats) float64 { return float64(s.CanceledAcquires) }},
		{"tgs_db_pool_acquire_wait_seconds_total", "Total time spent waiting for connections.", func(s PoolStats) float64 { return s.AcquireWait.Seconds() }},
	}
	for _, c := range counters {
		value := c.value
		if err := reg.NewCounterFunc(c.name, c.help, func() float64 { return value(stats()) }); err != nil {
			return err
		}
	}
	return nil
}
