# Observability strategy

The foundation uses structured JSON logs, API liveness/readiness endpoints, and zero-dependency Prometheus `0.0.4` operational metrics for both the API and outbox worker processes. Readiness checks PostgreSQL connectivity; liveness only indicates that the process is serving. Health responses reveal no database details.

Logs should carry operation and correlation context but never credentials, raw evidence, full event payloads, or unnecessary commercial data. OpenTelemetry, Prometheus server deployment, and Grafana dashboards remain planned until operational requirements warrant them.

## Metrics architecture

- **Implementation:** `internal/platform/metrics` provides a thread-safe, standard-library-only Prometheus text exposition (`text/plain; version=0.0.4; charset=utf-8`) registry.
- **Process separation:** The API and outbox worker run as separate OS processes, so each exposes its own `GET /metrics` endpoint:
  - API metrics are served on `HTTP_ADDR` (default `:8080`), alongside `/healthz` and `/readyz`.
  - Worker metrics are served on `WORKER_METRICS_ADDR` (default `:9091`) by a dedicated listener that exposes only `GET /metrics`.
- **Self-scrape exclusion:** The API HTTP middleware skips recording requests to `/metrics` so Prometheus scrapes do not inflate application traffic metrics or produce recursive scrape statistics.
- **Health endpoints unchanged:** `/healthz` and `/readyz` response bodies, status codes, and headers are unchanged.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `METRICS_ENABLED` | `true` | Enables or disables metrics registration and `GET /metrics` endpoints on both API and worker. Accepts `true`, `false`, `1`, or `0` (case-insensitive). |
| `WORKER_METRICS_ADDR` | `:9091` | `host:port` bind address for the outbox worker's metrics HTTP listener. Only validated and started when `METRICS_ENABLED=true`. |

When `METRICS_ENABLED=false`:
- The API does not register `GET /metrics` (returns `404 Not Found`) and does not record HTTP metrics.
- The worker uses a no-op metrics recorder and does not start its HTTP metrics listener.

## Exposed metrics

### HTTP API metrics

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `accordrail_http_requests_total` | `counter` | `method`, `route`, `status_class` | Total HTTP requests handled by the API (excluding `/metrics` scrapes). |
| `accordrail_http_request_duration_seconds` | `histogram` | `method`, `route`, `status_class` | HTTP request latency in seconds (excluding `/metrics` scrapes). |

Allowed HTTP label values:
- `method`: `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS`, `OTHER`
- `route`: `/healthz`, `/readyz`, `unmatched`
- `status_class`: `2xx`, `3xx`, `4xx`, `5xx`, `other`

### Outbox worker metrics

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `accordrail_outbox_events_claimed_total` | `counter` | *(none)* | Total events returned by successful `ClaimBatch` calls. |
| `accordrail_outbox_claim_errors_total` | `counter` | *(none)* | Total non-cancellation `ClaimBatch` errors. |
| `accordrail_outbox_events_in_flight` | `gauge` | *(none)* | Current number of outbox events actively executing in `processOne`. |
| `accordrail_outbox_events_processed_total` | `counter` | `outcome` | Mutually exclusive persisted processing outcomes. |
| `accordrail_outbox_event_processing_duration_seconds` | `histogram` | `outcome` | End-to-end `processOne` duration in seconds (handler execution plus `Ack`/`Fail` persistence). |

Allowed outbox `outcome` label values:
- `succeeded`: Handler returned `nil` and `Ack` succeeded.
- `failed`: Handler failed and `Fail` succeeded with status `failed` (retryable).
- `dead_letter`: Handler failed and `Fail` succeeded with status `dead_letter` (exhausted retries).
- `lease_lost`: `Ack` or `Fail` returned `ErrLeaseLost`. Never counted as `succeeded`, `failed`, or `dead_letter`.
- `store_error`: `Ack` or `Fail` failed with any other error (or an unexpected outcome value was normalized). Never counted as `succeeded`, `failed`, or `dead_letter`.

Histogram buckets (in seconds) for both HTTP and outbox latency histograms are:
`0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, +Inf` (emitted with cumulative `_bucket` values, `_sum`, and `_count`).

## Cardinality and security restrictions

All labels are normalized against fixed allowlists inside `internal/platform/metrics`. The following must **never** be used as metric labels:
- Organization IDs
- Event IDs or aggregate IDs
- Request IDs / correlation IDs
- Idempotency keys
- Raw request URLs or unmatched paths
- Error messages or database details
- Credentials, tokens, or business payloads

## Local scraping

With `METRICS_ENABLED=true` and both processes running locally:

```sh
# Scrape API metrics
curl http://localhost:8080/metrics

# Scrape worker metrics
curl http://localhost:9091/metrics
```

## Current limitations

- **Queue depth is not exposed.** The existing `outbox.Store` does not yet provide a queue-depth query, and running periodic or per-scrape `COUNT(*)` queries against `outbox_events` could add unnecessary database load as the table grows. Add queue depth only when an operational requirement warrants a dedicated, bounded query or sampling mechanism.
- **Process/runtime metrics (`go_*`, `process_*`) are not included** because the current implementation avoids adding third-party Prometheus client dependencies.
- **No tracing backend or Grafana dashboards** are provisioned in this repository yet.
