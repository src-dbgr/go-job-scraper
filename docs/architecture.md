# Architecture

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

- **Runs** start from a cron schedule per scraper or from `POST /api/v1/scrape/{scraper}`.
  At most one run per scraper runs at a time; every run ends after `scrape_run_timeout`.
- **Scrapers** use the JobCloud search API of both portals through one outbound HTTP client
  (`internal/httpx`): an honest User-Agent, a timeout per attempt, retries with backoff for
  429/502/503/504 and network errors (honouring `Retry-After`), a minimum `request_delay`
  between requests of one portal, and a circuit breaker that aborts a run after
  `max_consecutive_failures` failed fetches in a row.
- **Processor:** each new posting is turned into compact plain text and sent to an
  OpenAI-compatible chat endpoint. At most `concurrency` LLM requests are in flight,
  shared by all scrapers. Postings already stored are skipped; clearly non-IT postings are
  skipped by the LLM (`{"relevant": false}`).
- **Storage:** MongoDB collection `jobs`, unique by the posting's API URL.
- **Alerts:** after every run the jobs it saved are checked against saved searches from the
  config; matches go out as one message per profile to ntfy and/or a webhook (see
  [Job alerts](alerts.md)).
- **Code:** entry point `cmd/scraper`, wiring in `internal/app`, HTTP handlers in
  `internal/api`, run lifecycle in `internal/services`.
