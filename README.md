# Job Scraper

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8.svg)](https://go.dev/doc/devel/release)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

A Go service that scrapes IT job postings from the Swiss portals **jobs.ch** and **jobup.ch**,
structures each posting with an LLM (a local **Ollama** model by default, **OpenAI**
optionally), stores the result in **MongoDB** and serves statistics over a **REST API**, with
**Prometheus** metrics and provisioned **Grafana** dashboards.

## Features

- Scheduled and on-demand scrape runs with polite defaults: honest User-Agent, request delay,
  retries with backoff and a circuit breaker.
- LLM extraction into a fixed schema (skills, categories, languages, work model, salary, ...),
  normalised to canonical names independently of the model.
- Structured salary and listing lifecycle (`firstSeen`, `lastSeen`, delisted) for market
  statistics.
- REST API with an OpenAPI 3.1 contract and statistics endpoints for skills, salaries,
  locations and trends.
- Job alerts: saved searches sent to ntfy and/or a webhook after every run.
- Maintenance commands to rework stored jobs after a model, prompt or rule change.
- Prometheus metrics, Grafana dashboards, docker compose and Kubernetes manifests.

## Architecture

```mermaid
graph LR
    CR[Cron scheduler] --> S[Scraper service]
    API[REST API /api/v1] --> S
    S --> SC["Scrapers jobs.ch / jobup.ch<br/>(shared HTTP client)"]
    SC --> P["LLM processor<br/>Ollama (default) / OpenAI"]
    P --> DB[(MongoDB)]
    API --> DB
    S -. metrics .-> PR[Prometheus]
    GF[Grafana] --> PR
    GF -- Infinity --> API
```

Runs start from a cron schedule or the API; new postings go through the LLM and are stored in
MongoDB, already stored ones only update their listing state. Details:
[docs/architecture.md](docs/architecture.md).

## Quickstart

Prerequisites: Docker with Compose v2, and either [Ollama](https://ollama.com) on the host or
an OpenAI API key.

```bash
git clone https://github.com/src-dbgr/go-job-scraper.git
cd go-job-scraper
cp .env.example .env
# edit .env: set GRAFANA_ADMIN_PASSWORD (required), optionally API_TOKEN
```

**LLM, option A: Ollama on the host (default).** The app reaches it at
`host.docker.internal:11434`. The default model is large; see
[LLM resource use](docs/configuration.md#llm-resource-use) for smaller options.

```bash
ollama pull qwen3.8:27b
ollama serve            # if it is not already running as a service
```

**LLM, option B: OpenAI.** In `.env` set `PROCESSOR_TYPE=openai` and `OPENAI_API_KEY=...`.

Start the stack and trigger a first, small run:

```bash
docker compose up -d --build
curl http://127.0.0.1:8080/health                        # {"status":"healthy"}
curl -X POST "http://127.0.0.1:8080/api/v1/scrape/jobsch?pages=1"
# with API_TOKEN set: add -H "Authorization: Bearer $API_TOKEN"
curl http://127.0.0.1:8080/api/v1/scrapers/status        # watch the counts grow
curl -i "http://127.0.0.1:8080/api/v1/jobs?limit=5"
```

| Service | URL (loopback only) |
|---------|---------------------|
| API | <http://127.0.0.1:8080> |
| Metrics | <http://127.0.0.1:2112/metrics> |
| Prometheus | <http://127.0.0.1:9090> |
| Grafana | <http://127.0.0.1:3001> (user `admin`, password `GRAFANA_ADMIN_PASSWORD`) |
| MongoDB | `mongodb://127.0.0.1:27018` (no auth) |

The scheduler also starts runs on its own: jobs.ch every 6 hours at minute 0, jobup.ch at
minute 30 (cron in the container's time zone, UTC).

## Commands

The binary `job-scraper` (`go run ./cmd/scraper` locally, `/app/job-scraper` in the
container) starts the server without a command, or runs one of these:

| Command | Purpose |
|---------|---------|
| `alerts test --profile NAME` | Check an alert profile against stored jobs and send a test message ([alerts](docs/alerts.md#trying-out-a-profile)) |
| `normalize` | Apply the current normalization rules to stored jobs ([maintenance](docs/maintenance.md#normalize)) |
| `reprocess` | Run stored source data through the configured LLM again ([maintenance](docs/maintenance.md#reprocess)) |
| `backfill-seen` | Fill `firstSeen` and `source` of jobs stored before they existed ([maintenance](docs/maintenance.md#backfill-seen)) |
| `dedupe` | Remove duplicate jobs and restore the unique URL index ([maintenance](docs/maintenance.md#dedupe)) |
| `verify-listings` | Ask the portal whether jobs not seen lately are still listed ([maintenance](docs/maintenance.md#verify-listings)) |

## Documentation

| Topic | Document |
|-------|----------|
| Components and data flow | [docs/architecture.md](docs/architecture.md) |
| Configuration keys, local overrides, LLM settings | [docs/configuration.md](docs/configuration.md) |
| Job alerts (ntfy, webhook) | [docs/alerts.md](docs/alerts.md) |
| REST API routes and behaviour | [docs/api.md](docs/api.md), [docs/openapi.yaml](docs/openapi.yaml) |
| Normalisation, listing lifecycle, structured salary | [docs/job-data.md](docs/job-data.md) |
| Maintenance commands | [docs/maintenance.md](docs/maintenance.md) |
| Prometheus metrics | [docs/metrics.md](docs/metrics.md) |
| Grafana dashboards | [docs/grafana.md](docs/grafana.md) |
| Kubernetes deployment | [docs/kubernetes.md](docs/kubernetes.md) |
| Security, operations, troubleshooting | [docs/operations.md](docs/operations.md) |
| Local development and contributing | [docs/development.md](docs/development.md) |

Index of all documents: [docs/README.md](docs/README.md). Changes and upgrade notes:
[CHANGELOG.md](CHANGELOG.md).

## Development

Requirements: Go 1.27+, [golangci-lint](https://golangci-lint.run) v2, Docker for the
integration tests. Run `make check` before every commit; see
[docs/development.md](docs/development.md).

## License

GPL v3, see [LICENSE](LICENSE).
