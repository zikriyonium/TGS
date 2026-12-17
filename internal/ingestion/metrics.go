package ingestion

import "github.com/zikriyonium/TGS/internal/platform/metrics"

// RegisterMetrics registers the counters of a Processor. stats is usually
// Processor.Stats.
func RegisterMetrics(reg *metrics.Registry, stats func() Stats) error {
	counters := []struct {
		name  string
		help  string
		value func(Stats) int64
	}{
		{"tgs_ingest_messages_received_total", "Telemetry messages handled.", func(s Stats) int64 { return s.Received }},
		{"tgs_ingest_records_stored_total", "New records written to the database.", func(s Stats) int64 { return s.Stored }},
		{"tgs_ingest_duplicates_total", "Messages whose record was already stored.", func(s Stats) int64 { return s.Duplicates }},
		{"tgs_ingest_messages_rejected_total", "Messages that could not be accepted.", func(s Stats) int64 { return s.Rejected }},
		{"tgs_ingest_dead_letters_total", "Rejected messages kept in the dead-letter store.", func(s Stats) int64 { return s.DeadLettered }},
		{"tgs_ingest_missing_records_total", "Records detected as missing from gaps in a boot's sequence.", func(s Stats) int64 { return s.MissingRecords }},
	}
	for _, c := range counters {
		value := c.value
		if err := reg.NewCounterFunc(c.name, c.help, func() float64 { return float64(value(stats())) }); err != nil {
			return err
		}
	}
	return nil
}
