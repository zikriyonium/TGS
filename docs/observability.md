# Observability

The API and the worker can publish metrics in the Prometheus text format. They
are **off** unless `TGS_METRICS_ADDR` is set, for example
`127.0.0.1:9090` for the API and `127.0.0.1:9091` for the worker. The page
`GET /metrics` needs no login and is served on its own port, apart from the
API, so keep it on a private address and never expose it to the internet.

## Prometheus

```yaml
scrape_configs:
  - job_name: tgs-api
    static_configs: [{ targets: ["127.0.0.1:9090"] }]
  - job_name: tgs-worker
    static_configs: [{ targets: ["127.0.0.1:9091"] }]
rule_files:
  - deploy/monitoring/alerts.yml
```

## What is measured

| Metric | Process | Meaning |
|---|---|---|
| `tgs_http_requests_total{method,route,status}` | API | requests handled |
| `tgs_http_request_duration_seconds{method,route}` | API | histogram of the time taken |
| `tgs_http_requests_in_flight` | API | requests being handled |
| `tgs_job_runs_total`, `tgs_job_failures_total`, `tgs_job_skipped_total{job}` | worker | runs, failed runs, runs skipped because another instance held the lock |
| `tgs_job_last_duration_seconds`, `tgs_job_last_finished_timestamp_seconds{job}` | worker | how long and when (0: never) |
| `tgs_ingest_messages_received_total` | worker | telemetry messages handled |
| `tgs_ingest_records_stored_total` | worker | new records written |
| `tgs_ingest_duplicates_total` | worker | messages whose record already existed |
| `tgs_ingest_messages_rejected_total`, `tgs_ingest_dead_letters_total` | worker | messages refused, and kept for inspection |
| `tgs_ingest_missing_records_total` | worker | records missing from gaps in a boot's sequence |
| `tgs_db_pool_connections{state}` | both | acquired, idle, total, max |
| `tgs_db_pool_acquires_total`, `..._empty_acquires_total`, `..._canceled_acquires_total`, `..._acquire_wait_seconds_total` | both | how the pool is used and waited for |
| `go_*`, `process_start_time_seconds` | both | goroutines, memory, garbage collection, start time |
| `tgs_build_info{version,commit,date}` | both | the running build (value 1) |
| `tgs_metrics_dropped_total{reason}` | both | updates that were dropped (too many series or a wrong number of labels) |

The `route` label of the API is made from the request path: IDs become `{id}`,
other unknown parts `{x}`, and anything outside `/v1` and the health endpoints
`other`, so nobody can create series by requesting made-up URLs. A metric
family never has more than 2,000 series.

The job names are `partitions`, `aggregation`, `alerts`, `commands`,
`retention`, `dead-letter-purge` and, when push notifications are on,
`notifications`.

## Not yet

Counts of alerts raised and notifications sent, traces and dashboards.
