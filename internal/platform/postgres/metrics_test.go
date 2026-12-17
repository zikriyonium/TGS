package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/metrics"
)

func TestPoolMetrics(t *testing.T) {
	stats := PoolStats{
		Acquired: 3, Idle: 2, Total: 5, Max: 10,
		Acquires: 1000, EmptyAcquires: 12, CanceledAcquires: 1, AcquireWait: 2500 * time.Millisecond,
	}
	reg := metrics.NewRegistry()
	if err := RegisterPoolMetrics(reg, func() PoolStats { return stats }); err != nil {
		t.Fatal(err)
	}

	out := reg.Gather()
	for _, want := range []string{
		"tgs_db_pool_connections{state=\"acquired\"} 3\n",
		"tgs_db_pool_connections{state=\"idle\"} 2\n",
		"tgs_db_pool_connections{state=\"max\"} 10\n",
		"tgs_db_pool_connections{state=\"total\"} 5\n",
		"tgs_db_pool_acquires_total 1000\n",
		"tgs_db_pool_empty_acquires_total 12\n",
		"tgs_db_pool_canceled_acquires_total 1\n",
		"tgs_db_pool_acquire_wait_seconds_total 2.5\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	if err := RegisterPoolMetrics(reg, func() PoolStats { return stats }); apperr.CodeOf(err) != "metrics_exists" {
		t.Errorf("registering twice: %v", err)
	}
}
