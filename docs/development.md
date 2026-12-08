# Development notes

Start with `make check` (gofmt, build, vet, unit tests with `-race`, golangci-lint); it runs
in seconds and needs no Docker. `make test-integration` runs the testcontainers suite in
`tests/integration` (build tag `integration`, needs Docker; all upstreams are faked).
`AGENTS.md` lists the project rules in short form.

## Local development

Requirements: Go 1.27+, [golangci-lint](https://golangci-lint.run) v2, Docker for the
integration tests.

```bash
docker compose up -d mongodb      # MongoDB on 127.0.0.1:27018
cp .env.example .env              # loaded automatically outside containers
go run ./cmd/scraper              # or: make run (builds dist/job-scraper)
```

Outside the container the app reads `configs/config.yaml` and `prompts/` relative to the
working directory, so start it from the repository root. With Ollama on the same machine set
`OLLAMA_API_URL=http://localhost:11434/v1/chat/completions`.

| Make target | What it does |
|-------------|--------------|
| `make check` | gofmt, build, vet, unit tests with `-race`, golangci-lint; fast, no Docker. Run before every commit. |
| `make lint` | golangci-lint only (config in `.golangci.yml`) |
| `make test-unit` | `go test -race ./...` |
| `make test-integration` | testcontainers suite in `tests/integration` (build tag `integration`, needs Docker) |
| `make sec-check` | `govulncheck ./...` (install: `go install golang.org/x/vuln/cmd/govulncheck@latest`) |
| `make k8s-manifests` | render the Kubernetes manifests (see [Kubernetes](kubernetes.md)) |
| `make build` / `make run` | build `dist/job-scraper` / build and run it |
| `make docker-up` / `make docker-down` | `docker compose up -d` / `down` |

`make deps`, `make cover` and `make all` change `go.mod`/`go.sum` or start Docker; do not use
them as a quick check. CI (`.github/workflows/ci.yml`) runs on every push and pull request:
formatting, build, vet, unit tests, golangci-lint, govulncheck and the integration tests.

## Layout

| Path | Content |
|------|---------|
| `cmd/scraper` | entry point; loads `.env` outside containers, handles signals, dispatches the commands (`normalize`, `reprocess`, `backfill-seen`, `dedupe`, `verify-listings`, `alerts test`; none = server) |
| `internal/app` | wiring: config → storage, scrapers, processor, scheduler, API, metrics; shutdown |
| `internal/config` | loads `configs/config.yaml`, merges the optional `config.local.yaml`, applies env overrides and validates every key |
| `internal/httpx` | outbound HTTP client of the scrapers (User-Agent, retries, request delay) |
| `internal/scraper/jobsch` | JobCloud scraper used for jobs.ch and jobup.ch |
| `internal/processor` | LLM processor (OpenAI-compatible, used for Ollama and OpenAI) |
| `internal/parser` | tolerant parsing of the LLM output |
| `internal/services` | scrape run lifecycle (`scraper_service.go`, `run_*.go`) and statistics services |
| `internal/storage/mongodb` | MongoDB storage (`jobs`, `job_sources`, `locks`, `alerts_sent`), indexes created at startup |
| `internal/alerts` | job alerts: profile matching, bundled messages, ntfy and webhook channels, `alerts test` |
| `internal/maintenance` | `normalize`, `reprocess`, `backfill-seen`, `dedupe` and `verify-listings` commands on stored jobs, maintenance lock |
| `internal/lease` | leases in the `locks` collection (take, heartbeat, release) for scrapes and reprocess |
| `internal/api` | gorilla/mux router (`api.go`) and handlers |
| `internal/metrics` | Prometheus metrics (`domains/`) and the job collector |
| `configs/`, `prompts/` | defaults, Grafana provisioning and dashboards, LLM prompt |
| `deployments/kubernetes` | Kustomize manifests (render with `make k8s-manifests`) |

## Rules that are easy to break

- **A new `models.Job` field must be classified** for `reprocess`: add its BSON name to
  `reprocessedFields` (derived from the source data) or `keptFields` (identity) in
  `internal/maintenance/reprocess.go`; `TestEveryJobFieldIsClassified` fails otherwise.
  Fields the scrape run sets (`source`, `firstSeen`, `lastSeen`, `lastSeenPage`) are kept.
- **Defaults live only in `configs/config.yaml`.** No hardcoded fallbacks for model, query or
  page size in code. A new key needs a row in the key table of
  [configuration.md](configuration.md#keys).
- **Route order:** gorilla/mux takes the first match, so register fixed segments such as
  `/jobs/urls` before `/jobs/{id}`. Cover each route with an httptest test
  (`internal/api/routes_test.go`) and add it to the route table in
  [api.md](api.md#routes).
- **Mongo `$regex`:** never put user input in unescaped; use the helpers in
  `internal/services/regex.go` (`regexp.QuoteMeta`).
- **Context:** pass the caller's `ctx` down; no `context.Background()` outside `main` and
  tests.
- **Outgoing HTTP** needs a timeout and a User-Agent; scrapers use `internal/httpx`, never a
  bare `&http.Client{}`.
- **Errors in handlers** go through `respondError` (JSON with code); results through
  `respondJSON` (nil becomes `[]`/`{}`).
- **Grafana dashboard JSON** contains `\uXXXX` escapes; edit with exact text replacements.
- **Kubernetes ConfigMaps** are generated from `configs/` and `prompts/`; Kubernetes-only
  overrides go as env into `deployments/kubernetes/configmap.yaml`.
- The repository is public: never commit `.env`, binaries (`dist/`), database dumps or
  local runtime data.

## Adding a scraper

1. Implement `scraper.PaginatedScraper` (`internal/scraper/scraper.go`): `Scrape`,
   `ScrapePages` and `Name`. Use an `*httpx.Client` for every request, return
   `scraper.ErrAbortRun` (wrapped) for errors that should end the run, and report hits you
   do not return through `scraper.RunObserverFrom(ctx)` so the run counts stay complete.
   Report a hit skipped as known with its URL (`KnownSkipped(url)`): the run updates its
   `lastSeen` from these reports, one bulk write per page.
2. Register it in `initScrapers` (`internal/app/scraper.go`) and wrap it with
   `scraper.NewPaginatedMetricsDecorator(key, ...)`, as the JobCloud scrapers are: the
   metrics are labelled with the config key, not with `Name()`.
3. Add a `scrapers.<name>` section to `configs/config.yaml` (at least `base_url`,
   `schedule`, `default_pages`, `max_pages`, `request_delay`) and document it in
   [configuration.md](configuration.md#keys).

A portal on the JobCloud API needs no new code: `buildJobCloudScraper` takes the config key
and a display name.

## Adding an endpoint

1. Write the handler in `internal/api` with `respondJSON` / `respondError`, taking
   `r.Context()` for every query.
2. Register it in `setupRoutes` (`internal/api/api.go`) on `v1Router`; state-changing
   methods are then protected by the API token automatically.
3. Add a route test and a row in the [route table](api.md#routes) (and details further down
   in `docs/api.md` if the endpoint takes parameters).
4. Describe it in `docs/openapi.yaml` (path, parameters, response schema; reuse the
   components). `TestOpenAPISpecMatchesRoutes` fails until route and spec match. Lint the
   spec with `docker run --rm -v "$PWD/docs:/spec:ro" redocly/cli lint /spec/openapi.yaml`
   (the warnings `operation-4xx-response` for parameterless GET endpoints are expected).

## Job alerts

Profiles are parsed and validated in `internal/config/alerts.go` (keys compared without
case, unknown keys rejected). The scrape service collects the jobs a run saved and hands
them to `services.WithNewJobsHandler` when the run ends (`run_notify.go`); the handler is
`alerts.Notifier`. A new profile criterion needs: the key in `profileKeys`, the field in
`config.AlertProfile`, the check in `alerts.Matcher.Match`, rows in the matcher table test
and [alerts.md](alerts.md#matching). A new channel implements `alerts.Channel`, uses the client of
`alerts.NewHTTPClient` and must never put the target URL into an error (it may hold a
secret). Tests send only to `httptest` servers.

## Adding a metric

Define it in `internal/metrics/domains/` with `Namespace: "jobscraper"` and a subsystem,
record it where the event happens, and add it to the table in
[metrics.md](metrics.md). Durations are in
seconds (`_seconds`), counters end in `_total`.
