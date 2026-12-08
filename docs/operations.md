# Operations and security

- **Loopback only.** docker compose publishes every port on `127.0.0.1` only. MongoDB runs
  without authentication and the API is open without a token, so neither must be reachable
  from the network. For remote access use an SSH tunnel or a reverse proxy with
  authentication instead of binding to `0.0.0.0`. (Mongo auth is not enabled on purpose:
  switching an existing `mongodb_data` volume needs a manual user migration.)
- **API token.** Set `API_TOKEN` whenever the API is reachable by others; it protects every
  state-changing request (today `POST /api/v1/scrape/{scraper}`). GET endpoints, including
  all job data, stay readable. Without a token the app warns at startup if the API listens
  beyond localhost.
- **Secrets** belong in `.env` (git-ignored), the shell or Kubernetes Secrets, never in
  `configs/config.yaml`, `configs/config.local.yaml` or a commit (`ALERTS_NTFY_TOKEN` and
  `ALERTS_WEBHOOK_SECRET` are rejected in both files). An ntfy topic without a token is readable by anyone who knows its
  name; treat it like a secret too. `.env.example` lists the variables.
- **Polite scraping.** Keep the honest User-Agent (with your own contact URL in a fork),
  `request_delay` and the default schedules; the circuit breaker stops a run when a portal
  fails or blocks.
- **Shutdown.** On SIGINT/SIGTERM the app stops the scheduler, cancels running scrapes
  (status `Cancelled`, error `cancelled: shutdown`), stops the servers and closes MongoDB
  within about 25 s; compose and Kubernetes allow 30 s.
- **Upgrading** from an earlier version: read the breaking changes in
  [CHANGELOG.md](../CHANGELOG.md).

## Troubleshooting

| Symptom | Cause and fix |
|---------|---------------|
| `docker compose` aborts with `set GRAFANA_ADMIN_PASSWORD` | Set it in `.env`. |
| `required configuration field missing: scrape_run_timeout` | A custom `config.yaml` lacks the key; add `scrape_run_timeout: 2h` or set `SCRAPE_RUN_TIMEOUT`. |
| `invalid duration "20" (use a unit ...)` | Durations need a unit (`20s`). |
| Runs end as `CompletedWithErrors`/`Failed`, log shows `Client.Timeout` or `connection refused` to the LLM | Ollama is not running or not reachable from the container (`curl http://localhost:11434/api/tags` on the host), the model is not pulled, or it is too slow: raise `ollama.timeout`, use a smaller model. |
| Every job of a run counts as `skipped_known` | The jobs are already stored; nothing to do. |
| A run ends `Failed` with `scrape failed` | No search page could be fetched (`failed_pages` in the status), or the portal failed `max_consecutive_failures` times in a row (blocked, down, DNS, network); see the log and retry later. |
| `POST /scrape/...` returns 409 | That scraper is already running (also scheduled runs); check `/api/v1/scrapers/status`. |
| `POST /scrape/...` returns 409 "maintenance" | A `reprocess` or `dedupe` holds the maintenance lock; wait for it, or see [Maintenance](maintenance.md#load-and-locks). |
| Startup warning "Could not ensure MongoDB indexes (existing duplicate URLs may block unique index ...)" | Old data holds several jobs with the same `url`, so `uniq_url` is missing. Back up, check with `job-scraper dedupe --dry-run`, then run `job-scraper dedupe`; it creates the index itself. |
| `POST /scrape/...` returns 401 | `API_TOKEN` is set; send `Authorization: Bearer <token>`. |
| Status shows `timeout` | The run exceeded `scrape_run_timeout`; scrape fewer pages, raise the timeout or `ollama.concurrency` (with `OLLAMA_NUM_PARALLEL`). |
| Grafana panels are empty | The app must run and MongoDB must hold jobs; see [Grafana](grafana.md#troubleshooting). |
| Grafana login fails | The volume predates the password; reset it (see [Grafana](grafana.md#admin-password-of-an-existing-volume)). |
| Prometheus target down | With the app on the host instead of in compose, point `prometheus.yml` at `host.docker.internal:2112` (see the comment there). |
| `kubectl apply -k` fails | Expected; use `make -s k8s-manifests \| kubectl apply -f -`. |

Inspect the data directly with `mongosh "mongodb://127.0.0.1:27018/jobsdb"` and
`db.jobs.findOne()`. Raise `LOGGING_LEVEL=debug` to see every LLM request.
