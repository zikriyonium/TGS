package ingestion

import (
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/metrics"
)

func TestIngestionMetrics(t *testing.T) {
	stats := Stats{Received: 100, Stored: 90, Duplicates: 7, Rejected: 3, DeadLettered: 2, MissingRecords: 5}
	reg := metrics.NewRegistry()
	if err := RegisterMetrics(reg, func() Stats { return stats }); err != nil {
		t.Fatal(err)
	}

	out := reg.Gather()
	for _, want := range []string{
		"tgs_ingest_messages_received_total 100\n",
		"tgs_ingest_records_stored_total 90\n",
		"tgs_ingest_duplicates_total 7\n",
		"tgs_ingest_messages_rejected_total 3\n",
		"tgs_ingest_dead_letters_total 2\n",
		"tgs_ingest_missing_records_total 5\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	stats.Received = 150
	if !strings.Contains(reg.Gather(), "tgs_ingest_messages_received_total 150\n") {
		t.Error("the values must be read again at every scrape")
	}
	if err := RegisterMetrics(reg, func() Stats { return stats }); apperr.CodeOf(err) != "metrics_exists" {
		t.Errorf("registering twice: %v", err)
	}
}
