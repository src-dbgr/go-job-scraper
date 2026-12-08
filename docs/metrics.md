# Metrics

Prometheus metrics are served on `:2112/metrics` (compose: Prometheus scrapes `app:2112`
every 15 s, see `prometheus.yml`).
The `scraper` label of every `jobscraper_scraper_*` metric is the scraper's config key
(`jobsch`, `jobup`), the same value as in `/api/v1/scrapers/status`.

| Metric | Labels | Meaning |
|--------|--------|---------|
| `jobscraper_http_request_duration_seconds` | `handler`, `method`, `status` | API request duration (histogram) |
| `jobscraper_http_requests_total` | `handler`, `method`, `status` | API requests |
| `jobscraper_http_active_requests` | | Requests in progress |
| `jobscraper_scraper_operation_duration_seconds` | `scraper`, `status` | One fetch (search page with its detail requests) |
| `jobscraper_scraper_run_duration_seconds` | `scraper`, `status` | Whole run incl. LLM and saving; `status` = `completed`, `completed_with_errors`, `failed`, `cancelled` |
| `jobscraper_scraper_jobs_total` | `scraper`, `status` | Jobs returned by fetch operations |
| `jobscraper_scraper_job_results_total` | `scraper`, `result` | Every job a run found, by outcome `saved`, `skipped_known`, `skipped_non_it`, `failed` |
| `jobscraper_scraper_errors_total` | `scraper`, `error_type` | Scraper errors (incl. `panic`) |
| `jobscraper_processor_operation_duration_seconds` | `processor`, `status` | One LLM request, without the slot wait |
| `jobscraper_processor_errors_total` | `processor`, `error_type` | `timeout`, `connection`, `http_5xx`, `http_429`, `http_4xx`, `http_status`, `decode`, `empty`, `parse`, `no_title` |
| `jobscraper_processor_retries_total` | `processor` | LLM retries |
| `jobscraper_processor_tokens_total` | `processor`, `model`, `type` | Tokens from the response usage; `type` = `prompt`, `completion` |
| `jobscraper_processor_slot_wait_seconds` | `processor` | Wait for a free request slot |
| `jobscraper_processor_slot_waiting` | `processor` | Jobs waiting for a slot |
| `jobscraper_processor_requests_in_flight` | `processor` | LLM requests in flight |
| `jobscraper_storage_operation_duration_seconds` | `operation`, `status` | MongoDB operation duration |
| `jobscraper_storage_operations_total` | `operation`, `status` | MongoDB operations |
| `jobscraper_storage_connections_active` | | Active MongoDB connections |
| `jobscraper_alerts_matched_total` | `profile` | Newly saved jobs that matched an alert profile (before the check for jobs already reported) |
| `jobscraper_alerts_sent_total` | `profile`, `channel`, `result` | Alert messages per profile and channel (`ntfy`, `webhook`); `result` = `success`, `error` (after all retries) |
| `total_jobs`, `jobs_by_category` | `category` | Stored jobs, read from MongoDB (cached 30 s) |

`processor` is the provider (`ollama`, `openai`); `scraper` is the config key (`jobsch`,
`jobup`). Per run the app logs `Scrape run LLM summary` (requests, LLM time, slot wait,
tokens) at info level, per request `LLM request finished` at debug level.
