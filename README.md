# Job Scraper

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8.svg)](https://go.dev/doc/devel/release)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

A Go service that scrapes IT job postings from the Swiss portals **jobs.ch** and **jobup.ch**,
structures each posting with an LLM (a local **Ollama** model by default, **OpenAI**
optionally), stores the result in **MongoDB** and serves statistics over a **REST API**, with
**Prometheus** metrics and provisioned **Grafana** dashboards.

- [Architecture](#architecture)
- [Quickstart (docker compose)](#quickstart-docker-compose)
- [Local development](#local-development)
- [Configuration](#configuration)
- [Job alerts](#job-alerts)
- [API reference](#api-reference)
- [Metrics](#metrics)
- [Grafana](#grafana)
- [Kubernetes](#kubernetes)
- [Operations and security](#operations-and-security)
- [Troubleshooting](#troubleshooting)
- [Changelog](CHANGELOG.md) · [License](#license)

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
  [Job alerts](#job-alerts)).
- **Code:** entry point `cmd/scraper`, wiring in `internal/app`, HTTP handlers in
  `internal/api`, run lifecycle in `internal/services`.

## Quickstart (docker compose)

Prerequisites: Docker with Compose v2, and either [Ollama](https://ollama.com) on the host or
an OpenAI API key.

```bash
git clone https://github.com/src-dbgr/go-job-scraper.git
cd go-job-scraper
cp .env.example .env
# edit .env: set GRAFANA_ADMIN_PASSWORD (required), optionally API_TOKEN
```

**LLM, option A: Ollama on the host (default).** The app reaches it at
`host.docker.internal:11434`.

```bash
ollama pull qwen3.8:27b
ollama serve            # if it is not already running as a service
```

> **Resource use.** The default 27B model loads into (V)RAM roughly at its download size
> (`ollama list`) and keeps the GPU busy for about 30–45 s per posting; with
> `keep_alive: 30m` it stays loaded between jobs. A run of 5 pages × 20 hits can take an hour
> and noticeably slows the machine. On smaller hardware pick a smaller model
> (`OLLAMA_MODEL=...` in `.env`), scrape fewer pages, run less often (`scrapers.*.schedule`),
> or set `JOBSCRAPER_OLLAMA_KEEP_ALIVE=0` to free the memory after each request.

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
| `make k8s-manifests` | render the Kubernetes manifests (see [Kubernetes](#kubernetes)) |
| `make build` / `make run` | build `dist/job-scraper` / build and run it |
| `make docker-up` / `make docker-down` | `docker compose up -d` / `down` |

`make deps`, `make cover` and `make all` change `go.mod`/`go.sum` or start Docker; do not use
them as a quick check. CI (`.github/workflows/ci.yml`) runs on every push and pull request:
formatting, build, vet, unit tests, golangci-lint, govulncheck and the integration tests.

Contributor notes (adding a scraper, an endpoint or a metric): [docs/development.md](docs/development.md).

## Configuration

`configs/config.yaml` is the single place for defaults. **Every key can be overridden by an
environment variable** named after its path in upper case with dots replaced by underscores
(`ollama.model` → `OLLAMA_MODEL`, `scrapers.jobsch.query` → `SCRAPERS_JOBSCH_QUERY`). Empty
variables are ignored; `${VAR}` placeholders in the YAML are not expanded. **Durations need a
unit** (`500ms`, `20s`, `2h`); a bare number is rejected. Invalid values stop the app at
startup with a message naming the key.

**Local overrides.** Personal settings, above all your alert profiles, do not belong in the
versioned `config.yaml`. Put them into `configs/config.local.yaml` (git-ignored, never copied
into the image; start from `cp configs/config.local.example.yaml configs/config.local.yaml`).
If it exists next to the `config.yaml` in use (`./configs` or `JOBSCRAPER_CONFIG_PATH`), it is
merged over `config.yaml` at startup and the log says `Merged local config override`:

- mappings are merged key by key, so set only the keys you change;
- lists, e.g. `alerts.profiles`, **replace** the list of `config.yaml` as a whole (they are
  not appended);
- environment variables still override both files;
- the secrets rule applies to it as well: `alerts.ntfy.token` or `alerts.webhook.secret` in
  it stop the app.

`JOBSCRAPER_CONFIG_LOCAL` names another file instead; that file must exist. Without a local
file nothing changes. docker compose mounts `./configs` read-only at `/app/configs`, so the
container reads the same file (restart the app after a change).

| Key | Env variable | Default | Meaning |
|-----|--------------|---------|---------|
| `api.port` | `API_PORT` | `8080` | API port (1..65535) |
| `api.token` | `API_TOKEN` | empty | Bearer token for state-changing requests; empty = open (local use only). Never set it in the file. |
| `mongodb.uri` | `MONGODB_URI` | `mongodb://localhost:27018` | `mongodb://` or `mongodb+srv://` URI (compose: `mongodb://mongodb:27017`) |
| `mongodb.database` | `MONGODB_DATABASE` | `jobsdb` | Database name |
| `processor.type` | `PROCESSOR_TYPE` | `ollama` | `ollama` or `openai` |
| `processor.prompt_dir` | `PROCESSOR_PROMPT_DIR`, `JOBSCRAPER_PROMPT_PATH` | `prompts` | Directory with `job_extraction.txt`, relative to the working directory |
| `processor.structured_output` | `PROCESSOR_STRUCTURED_OUTPUT` | `true` | Send the result's JSON schema as `response_format` `json_schema` (strict); `false` = plain JSON mode (`json_object`) |
| `scrape_run_timeout` | `SCRAPE_RUN_TIMEOUT` | `2h` | **Required.** Deadline of every run; a hanging run is cancelled and frees its scraper |
| `scrape_failure_threshold` | `SCRAPE_FAILURE_THRESHOLD` | `0.2` | Share (0..1) of failed relevant jobs above which a run ends as `CompletedWithErrors` (or `Failed` if nothing was saved) |
| `scrape_failure_min_jobs` | `SCRAPE_FAILURE_MIN_JOBS` | `5` | Relevant jobs (>= 1) from which on the share is judged; below, any failure means `CompletedWithErrors` |
| `listing_stale_after` | `LISTING_STALE_AFTER` | `7d` | A job no scrape run has found for this long counts as no longer listed (`/jobs?active=`, `/stats/active-jobs`, `/stats/listing-duration`); whole days (`7d`) or a duration with unit (`36h`), at least `1h`. See [Listing lifecycle](#listing-lifecycle-firstseen-lastseen) |
| `listing_safe_page_margin` | `LISTING_SAFE_PAGE_MARGIN` | `1` | A job not seen for `listing_stale_after` only counts as delisted if it was last seen on a page `<= default_pages − 1 − margin` of its scraper; otherwise it is "uncertain" (0..100) |
| `scrapers.<name>.base_url` | `SCRAPERS_JOBSCH_BASE_URL`, `SCRAPERS_JOBUP_BASE_URL` | `https://www.jobs.ch/api/v1`, `https://www.jobup.ch/api/v1` | JobCloud API base URL; a scraper without config section is disabled |
| `scrapers.<name>.api_key` | `SCRAPERS_<NAME>_API_KEY` | unset | Optional; the API needs none today |
| `scrapers.<name>.default_pages` | `SCRAPERS_<NAME>_DEFAULT_PAGES` | `5` | Pages per scheduled run and per API run without `pages` (<= `max_pages`) |
| `scrapers.<name>.max_pages` | `SCRAPERS_<NAME>_MAX_PAGES` | `20` | Upper limit for `pages` |
| `scrapers.<name>.page_size` | `SCRAPERS_<NAME>_PAGE_SIZE` | `20` | Search hits per page |
| `scrapers.<name>.query` | `SCRAPERS_<NAME>_QUERY` | `software` | Search term; empty = all listed jobs |
| `scrapers.<name>.schedule` | `SCRAPERS_<NAME>_SCHEDULE` | `0 */6 * * *` (jobsch), `30 */6 * * *` (jobup) | Five-field cron expression |
| `scrapers.<name>.request_delay` | `SCRAPERS_<NAME>_REQUEST_DELAY` | `500ms` | Minimum gap between requests of one portal; `0` or >= `10ms` |
| `scrapers.<name>.max_consecutive_failures` | `SCRAPERS_<NAME>_MAX_CONSECUTIVE_FAILURES` | `5` | Circuit breaker: abort the run after this many failed fetches in a row |
| `http_client.timeout` | `HTTP_CLIENT_TIMEOUT` | `20s` | Per attempt, >= `1s` |
| `http_client.user_agent` | `HTTP_CLIENT_USER_AGENT` | `job-scraper/{version} (+https://github.com/src-dbgr/go-job-scraper)` | `{version}` = build version; set your own contact URL in a fork, do not pose as a browser |
| `http_client.max_attempts` | `HTTP_CLIENT_MAX_ATTEMPTS` | `3` | 1..10 attempts for 429/502/503/504 and network errors (idempotent requests only) |
| `http_client.backoff_base` | `HTTP_CLIENT_BACKOFF_BASE` | `500ms` | First retry backoff (>= `10ms`), doubles per retry, with jitter |
| `http_client.max_retry_after` | `HTTP_CLIENT_MAX_RETRY_AFTER` | `30s` | Cap for a server's `Retry-After` (>= `1s`) |
| `logging.level` | `LOGGING_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `prometheus.port` | `PROMETHEUS_PORT` | `2112` | Metrics port; `0` = pick a free port |
| `ollama.api_url` | `OLLAMA_API_URL` | `http://host.docker.internal:11434/v1/chat/completions` | OpenAI-compatible endpoint of Ollama |
| `ollama.api_key` | `OLLAMA_API_KEY` | `ollama` | Sent as bearer token; a local Ollama ignores it (the `ollama` CLI reads this name for ollama.com, so do not export a real key under it in the server shell) |
| `ollama.model` | `OLLAMA_MODEL` | `qwen3.8:27b` | Model name as in `ollama list` |
| `ollama.timeout` | `OLLAMA_TIMEOUT` | `300s` | Per request (>= `1s`), without the wait for a free slot |
| `ollama.concurrency` | `OLLAMA_CONCURRENCY` | `1` | 1..64 requests in flight; raise only with `OLLAMA_NUM_PARALLEL` > 1 on the Ollama server |
| `ollama.keep_alive` | `JOBSCRAPER_OLLAMA_KEEP_ALIVE` | `30m` | `-1` = keep the model loaded, `0` = unload after each request, else a duration >= `1s`. `OLLAMA_KEEP_ALIVE` is deliberately not read. |
| `ollama.temperature` | `OLLAMA_TEMPERATURE` | `0` | Sampling temperature |
| `ollama.max_tokens` | `OLLAMA_MAX_TOKENS` | `2048` | Completion token limit |
| `ollama.top_p` | `OLLAMA_TOP_P` | `1` | Nucleus sampling |
| `openai.api_key` | `OPENAI_API_KEY` | empty | Required when `processor.type` is `openai` |
| `openai.api_url` | `OPENAI_API_URL` | `https://api.openai.com/v1/chat/completions` | Chat completions endpoint |
| `openai.model` | `OPENAI_MODEL` | `gpt-4o-mini` | Model name |
| `openai.timeout` | `OPENAI_TIMEOUT` | `300s` | Per request (>= `1s`), without the slot wait |
| `openai.concurrency` | `OPENAI_CONCURRENCY` | `4` | 1..64 requests in flight |
| `openai.temperature` | `OPENAI_TEMPERATURE` | `0` | Sampling temperature |
| `openai.max_tokens` | `OPENAI_MAX_TOKENS` | `4096` | Completion token limit |
| `openai.top_p` | `OPENAI_TOP_P` | `1` | Nucleus sampling |
| `openai.frequency_penalty` | `OPENAI_FREQUENCY_PENALTY` | `0` | Sent only if not 0 |
| `openai.presence_penalty` | `OPENAI_PRESENCE_PENALTY` | `0` | Sent only if not 0 |
| `alerts.profiles` | (file only) | `[]` | Saved searches; empty = no alerts. Keep your own in `config.local.yaml`. See [Job alerts](#job-alerts) |
| `alerts.max_items` | `ALERTS_MAX_ITEMS` | `10` | Jobs listed per message (1..50); more are summed up as "and N more" |
| `alerts.timeout` | `ALERTS_TIMEOUT` | `5s` | Per HTTP attempt of a channel, >= `1s`; `timeout × max_attempts` must not exceed 30 s |
| `alerts.max_attempts` | `ALERTS_MAX_ATTEMPTS` | `3` | 1..10 attempts per message and channel; what is retried depends on the channel (see [Job alerts](#job-alerts)) |
| `alerts.ntfy.url` | `ALERTS_NTFY_URL` | `https://ntfy.sh` | ntfy server (ntfy.sh or self-hosted) |
| `alerts.ntfy.topic` | `ALERTS_NTFY_TOPIC` | empty | ntfy topic (1-64 of `A-Za-z0-9_-`); empty = ntfy off |
| — | `ALERTS_NTFY_TOKEN` | unset | ntfy access token, sent as `Authorization: Bearer`; **env only**, a key in the file is rejected |
| `alerts.webhook.url` | `ALERTS_WEBHOOK_URL` | empty | Generic webhook (JSON POST); empty = off |
| `alerts.webhook.secret_header` | `ALERTS_WEBHOOK_SECRET_HEADER` | `X-Job-Scraper-Secret` | Header that carries the webhook secret |
| — | `ALERTS_WEBHOOK_SECRET` | unset | Webhook secret; **env only**; unset = no header |

`<name>` is `jobsch` or `jobup`, `<NAME>` the same in upper case. Further environment
variables:

| Variable | Meaning |
|----------|---------|
| `JOBSCRAPER_CONFIG_PATH` | Extra directory searched for `config.yaml` before `./configs` (`/app/configs` in the image); `config.local.yaml` is looked for next to the `config.yaml` found |
| `JOBSCRAPER_CONFIG_LOCAL` | Explicit path of the local override file instead of `config.local.yaml` next to `config.yaml`; must exist |
| `JOBSCRAPER_IN_CONTAINER` | `true` skips loading `.env` |
| `GRAFANA_ADMIN_PASSWORD` | **Required by docker compose**; Grafana admin password for a new `grafana_data` volume |

**LLM behaviour.** Requests ask for JSON output. With `processor.structured_output: true`
(default) they send the JSON schema of the result as `response_format:
{"type":"json_schema", ...}` in strict mode: every field of a job the LLM fills plus
`relevant` and the stated salary amounts (`salaryAmountMin`, `salaryAmountMax`), with enums
for `employmentType`, `workModel`, `salaryCurrency`, `salaryPeriod` and the categories named
in the prompt. OpenAI enforces the
schema; Ollama supports it according to the strings of the Ollama 0.40.21 binary (not yet
verified in a real run) and turns it into a grammar. If the endpoint rejects the schema with
a 400, the job is retried once with `json_object`, a warning is logged and `json_object` is
used for the rest of the process. Further: for Ollama the app also disables reasoning
(`think: false` and `reasoning_effort: "none"`; only the latter takes effect on Ollama's
OpenAI-compatible endpoint, tested with Ollama 0.40.21, older versions may keep reasoning).
The slot wait does not count against the request
`timeout` but does count against `scrape_run_timeout`; at startup the app logs a worst-case
estimate (`max_pages × page_size × timeout / concurrency`). A connection error, 5xx or 429 is
retried once (after 2 s or the 429's `Retry-After`, at most 30 s); a timeout is not retried.

**Normalisation of LLM results.** Independently of the model, every result is cleaned up
right after parsing, so answers of older prompts or other models profit as well:

- Skills become single canonical names from a small taxonomy
  (`internal/parser/taxonomy.go`): `golang` → `Go`, `k8s` → `Kubernetes`, `Java 17` → `Java`,
  `.net core` → `.NET`, `postgres` → `PostgreSQL`. Entries are always split at `,` `;` `|`;
  filler such as "experience with", "Kenntnisse in" or "mindestens 3 Jahre" is cut off;
  "or", "and" and `/` split only when every part is a known skill (`Ruby or Golang or C++` →
  `Ruby`, `Go`, `C++`; `SWIFT/SEPA` and `UI/UX` stay whole). Short names stay as written
  (`Abacus ERP`, `Azure DevOps`); sentences are reduced to the known skills they name.
- Spoken languages move from the skill lists to `languages`, which holds English names only
  (`German C1`, `Stilsicheres Deutsch in Wort und Schrift` → `German`).
- Duplicates are removed case-insensitively; a must-have skill is not repeated as optional.
- `employmentType` becomes `full-time`, `part-time`, `contract`, `internship` (also
  apprenticeships) or `temporary`; a workload range counts by its upper bound (`80-100%` →
  `full-time`). Unrecognised text is kept.
- The new field `workModel` is `onsite`, `hybrid` or `remote`. `remote` keeps its meaning
  "remote work possible" (true for `hybrid` and `remote`), so existing statistics stay
  comparable.
- Empty lists are stored as `[]`, never `null`.
- The structured salary: `salaryMin`, `salaryMax` (gross per year at 100 %, missing = bound
  unknown), `salaryCurrency` (`CHF`, `EUR`, `USD`, `GBP`; missing if not recognisable),
  `salaryPeriod` (`year`, `month`, `day`, `hour`: how the posting stated it) and
  `salarySource`. The free text `salary` stays. Precedence: structured portal fields
  (`source`; the JobCloud detail data has none today), then the amounts the LLM read
  (`llm`: `salaryAmountMin/Max`, `salaryCurrency`, `salaryPeriod` in the schema, only when
  the posting states the number), then the deterministic parser on the `salary` text
  (`parsed`, `internal/parser/salary.go`). See [Structured salary](#structured-salary).

Jobs stored before this change are not rewritten. The skill endpoints
(`/stats/mustskills/{skill}` etc.) accept synonyms and also find older jobs stored under one
(`golang` finds `Go` and `golang`).

## Job alerts

Job seekers learn about new matching postings right away instead of searching dashboards.
Saved searches ("profiles") live in the config under `alerts.profiles`, on purpose not behind
an API endpoint, so that no new writable surface is exposed. Put your own profiles into the
git-ignored `configs/config.local.yaml` (see [Local overrides](#configuration)), not into the
public `configs/config.yaml`; the shipped list is empty. A profile list in the local file
replaces the one of `config.yaml` completely. After every scrape
run (scheduled or `POST /api/v1/scrape/{scraper}`) the jobs **saved in that run** are checked
against every profile; each profile with matches gets **one** message per channel. Nothing
is sent unless at least one profile and one channel are configured (default: none).

```yaml
alerts:
  ntfy:
    topic: ""          # set ALERTS_NTFY_TOPIC instead, see below
  profiles:
    - name: example                  # letters, digits, _ . -; unique
      scrapers: [jobsch, jobup]        # optional; omitted = all
      categories: [SOFTWARE_DEVELOPER]
      mustSkills: [python]             # all required
      anySkills: [SQL, Docker]       # at least one
      locations: [Basel]             # whole words of the location
      workModel: [hybrid, remote]      # onsite, hybrid, remote
      salaryMinCHF: 120000             # yearly, structured CHF salary
      includeWithoutSalary: true       # also jobs without a structured CHF salary
      experienceMax: 5                 # years asked for at most
      keywords: [Senior, Backend]      # substring of the title
```

**Matching** uses the normalised fields only (no LLM call). An omitted key does not filter;
a job must pass every key that is set. Within a list one entry suffices, except
`mustSkills`, where every entry is required (`mustSkills` = "I insist on these",
`anySkills` = "one of these will do").

- `categories` must be values of `models.ValidJobCategories` (case is ignored); unknown
  categories, `workModel` values, scraper keys or misspelt keys (e.g. `mustSkill`) stop the
  app at startup.
- Skills are compared by their canonical name from the skill taxonomy, against the job's
  `mustSkills` and `optionalSkills`: `golang` finds `Go`, `k8s` finds `Kubernetes`,
  `Java 17` finds `Java`; case is ignored.
- `locations` and `keywords` are plain text (no regular expression, every character is
  literal); case and common accents are ignored and Unicode is normalised (NFC):
  `Zurich` finds `Zürich`, `geneve` finds `Genève`. `locations` must match whole words
  (`Bern` finds `3018 Bern-Bümpliz`, not `Bernex`; `St. Gallen` works), `keywords` any
  part of the title or of the title as published on the portal (`engineer` finds
  `Engineering Manager`).
- `workModel`: jobs processed before `workModel` existed count as `remote` if their
  `remote` flag is set, otherwise as unknown (no match).
- `salaryMinCHF` compares with the upper bound of the structured salary (`salaryMax`, else
  `salaryMin`) and needs `salaryCurrency: CHF`; other currencies are not converted and
  count like a job without salary, which matches only with `includeWithoutSalary: true`.
- `experienceMax`: a job that states no experience (0) always passes.

**Channels.** Every profile goes to every configured channel.

- **ntfy** ([ntfy.sh](https://ntfy.sh) or a self-hosted server): set `ALERTS_NTFY_TOPIC`
  (and `ALERTS_NTFY_URL` for your own server). The app publishes with ntfy's JSON API; for a
  single job with an http(s) link, tapping the notification opens the posting. Subscribe to the topic in the
  ntfy app or at `https://ntfy.sh/<topic>`.
  **Topics without access control are public:** anyone who knows or guesses the name can
  read your alerts. Use a long random topic name (e.g.
  `jobs-$(openssl rand -hex 12)`) or a protected topic with an access token in
  `ALERTS_NTFY_TOKEN` (sent as `Authorization: Bearer`).
- **Webhook**: `ALERTS_WEBHOOK_URL` gets a JSON POST; with `ALERTS_WEBHOOK_SECRET` set, the
  secret is sent in the header `alerts.webhook.secret_header` (default
  `X-Job-Scraper-Secret`) for the receiver to check. Body:

  ```json
  {"profile": "example", "title": "2 new jobs for example", "text": "• ...",
   "total": 2, "more": 0, "test": false,
   "jobs": [{"title": "Senior Backend Engineer (Go)", "company": "Beispiel Software AG",
             "location": "Zürich", "salary": "CHF 110'000–130'000 per year",
             "workModel": "hybrid", "source": "jobsch",
             "link": "https://www.jobs.ch/de/stellenangebote/detail/.../"}]}
  ```

Every webhook request carries an `Idempotency-Key` header (the same for the same profile,
jobs and test flag), so a receiver can drop a message delivered twice after a retry. ntfy
ignores the header; ntfy requests are therefore retried only where nothing was published
(see below). Secrets are read from the environment
only; a `token` or `secret` key in `config.yaml` is rejected. Example ntfy message (invented
jobs):

```text
3 new jobs for example
• Senior Backend Engineer (Go) – Beispiel Software AG, Zürich, CHF 110'000–130'000 per year
  https://www.jobs.ch/de/stellenangebote/detail/.../
• Platform Engineer – Muster Cloud GmbH, Basel
  https://www.jobup.ch/fr/emplois/detail/.../
• Go Developer – Fiktiv Data AG, Zürich, from CHF 120'000 per year
  https://www.jobs.ch/de/stellenangebote/detail/.../
```

With more than `alerts.max_items` matches the list ends with "… and N more".

**Delivery and failures.** Each channel has its own HTTP client (`alerts.timeout` per
attempt, `alerts.max_attempts`, the User-Agent and backoff of `http_client`). Redirects
are not followed: a 3xx is an error ("redirect not followed; configure the final URL").
Logs and errors show only scheme and host of a channel URL, never path or query.

- Webhook: network errors (also timeouts), 429 and every 5xx are retried; other 4xx not.
- ntfy: only connection errors before anything was sent, 429 and 503 are retried. A timeout
  or another 5xx after the request reached the server is not retried, so that a message
  is never pushed twice.

A message that still fails is logged and counted
(`jobscraper_alerts_sent_total{result="error"}`); the run itself is not affected and keeps
its status. The alerts of a run may take 30 s in all: every profile with matches gets an
equal share of what is left, at least 5 s, and its channels are sent to in parallel, so a
hanging channel cannot starve the other profiles. `alerts.timeout × alerts.max_attempts`
must fit in the 30 s (checked at startup). Once a shutdown has begun, alerts still running
end at the latest 10 s after it began.

**Each job is reported at most once per profile and channel.** Reported jobs are recorded
in the MongoDB collection `alerts_sent` (`profile`, `channel`, `url`, `sentAt`; unique per
profile, channel and URL, removed by a TTL index after 90 days), so restarts, a second
instance or a job saved again (e.g. after it was deleted) do not alert twice. The records
are written before sending; if a channel fails, its records are removed again, the others
stay. **Nothing is delivered later:** a message that failed on a channel is lost for that
channel (only the log and the metric tell), unless the same jobs are saved as new again.
If MongoDB does not answer within 3 s, the message is sent without records (a rare
duplicate is preferred to a lost alert). Jobs updated by `normalize` or `reprocess` are not
new and never alerted. The unique index of the first version (`uniq_profile_url`, without
channel) is dropped at startup.

**Trying out a profile.** `job-scraper alerts test --profile NAME [--dry-run] [--days N]`
checks the stored jobs first seen in the last N days (default 7) against the profile and
prints the matches. Without `--dry-run` it also sends them (or a "no matching jobs" note)
as a test message, marked `[Test]`, to every configured channel; it fails if none is
configured. Test messages are not recorded in `alerts_sent`.

```bash
go run ./cmd/scraper alerts test --profile example --dry-run
# Profile example: 3 of 214 jobs first seen since 2026-12-01 match
# - Senior Backend Engineer (Go) – Beispiel Software AG, Zürich, CHF 110'000–130'000 per year, hybrid
#   https://www.jobs.ch/de/stellenangebote/detail/.../
# ...
# Dry run: nothing sent.
```

To add a profile, copy the example and edit it:

```bash
cp configs/config.local.example.yaml configs/config.local.yaml
```

```yaml
# configs/config.local.yaml
alerts:
  profiles:
    - name: example
      categories: [SOFTWARE_DEVELOPER]
      anySkills: [Python]
      locations: [Basel]
```

Check it with `job-scraper alerts test --profile example --dry-run`, then restart the app
(`docker compose restart app`; compose mounts `./configs` into the container, no rebuild
needed). For Kubernetes see [docs/kubernetes.md](docs/kubernetes.md). docker compose passes
the `ALERTS_NTFY_*` and `ALERTS_WEBHOOK_*` variables from `.env` to the app. There is no API
endpoint for alerts.

## API reference

Base path `/api/v1` (except `/health`). All responses are JSON; errors are
`{"error": "...", "code": "..."}`. Behaviour, status codes and examples:
[docs/api.md](docs/api.md). Machine-readable contract (OpenAPI 3.1, parameters and response
schemas, usable for generated clients): [docs/openapi.yaml](docs/openapi.yaml); a unit test
keeps its paths in line with the registered routes.

| Method | Path | Parameters | Returns |
|--------|------|------------|---------|
| GET | `/health` | | `{"status":"healthy"}` |
| POST | `/api/v1/scrape/{scraper}` | `{scraper}` = `jobsch` \| `jobup`; `pages` 1..`max_pages` (default `default_pages`); bearer token if configured | 202, or 400/401/404/409/503 |
| GET | `/api/v1/scrapers/status` | | Current or last run per scraper with counts |
| GET | `/api/v1/jobs` | `limit` 1..500 (50), `skip`/`offset`, `sort` `-postingDate` \| `postingDate` \| `-lastSeen` \| `lastSeen` \| `-firstSeen` \| `firstSeen`, `active` `true` \| `false` \| `uncertain` | Page of jobs without `description`; header `X-Total-Count` (jobs matching `active`) |
| GET | `/api/v1/jobs/urls` | | URLs of all stored jobs |
| GET | `/api/v1/jobs/{id}` | `{id}` = 24-char hex ObjectID | Full job |
| GET | `/api/v1/stats/top-job-categories` | | Most frequent categories |
| GET | `/api/v1/stats/avg-experience-by-category` | | Average years of experience per category |
| GET | `/api/v1/stats/remote-vs-onsite` | | Remote vs on-site counts |
| GET | `/api/v1/stats/top-skills` | | Most frequent must-have skills |
| GET | `/api/v1/stats/top-optional-skills` | | Most frequent optional skills |
| GET | `/api/v1/stats/benefits-by-company-size` | | Benefits per company size |
| GET | `/api/v1/stats/avg-salary-by-education` | | Average numeric salary per education level |
| GET | `/api/v1/stats/job-postings-trend` | | Postings over time |
| GET | `/api/v1/stats/languages-by-location` | | Required languages per location |
| GET | `/api/v1/stats/employment-types` | | Employment type counts |
| GET | `/api/v1/stats/remote-work-by-category` | | Remote share per category |
| GET | `/api/v1/stats/technology-trends` | | Skill counts over time |
| GET | `/api/v1/stats/job-requirements-by-location` | | Requirements per location |
| GET | `/api/v1/stats/remote-vs-onsite-by-industry` | | Remote vs on-site per industry |
| GET | `/api/v1/stats/job-categories-by-company-size` | | Categories per company size |
| GET | `/api/v1/stats/skills-by-experience-level` | | Skills per experience level |
| GET | `/api/v1/stats/companies-by-size` | | Companies with their largest known size |
| GET | `/api/v1/stats/companies-by-size/{sizeType}` | `{sizeType}` = `small` \| `medium` \| `large` | Companies of that size |
| GET | `/api/v1/stats/company-size-distribution` | | Jobs per size bucket incl. `Unknown` |
| GET | `/api/v1/stats/job-postings-per-day` | | Postings per day |
| GET | `/api/v1/stats/job-postings-per-month` | | Postings per month |
| GET | `/api/v1/stats/job-postings-per-company` | | Postings per company |
| GET | `/api/v1/stats/mustskills/{skill}` | `{skill}` literal, case-insensitive; synonyms included (`golang` = `Go`) | Daily frequency as must-have skill |
| GET | `/api/v1/stats/optionalskills/{skill}` | `{skill}` | Daily frequency as optional skill |
| GET | `/api/v1/stats/job-categories-counts` | | Jobs per category |
| GET | `/api/v1/stats/location-count` | `q` 1..10 times, 1..100 chars | `{"count": n}` of jobs whose location contains any `q` |
| GET | `/api/v1/stats/new-postings-per-day` | | Jobs per calendar day (Europe/Zurich) of `firstSeen` (first found by a scrape run) |
| GET | `/api/v1/stats/listing-duration` | `window` (`180d`): jobs last seen within it | Median, p75, p90 of the days delisted jobs (safely or verified) were listed (`lastSeen - firstSeen`), overall and per category; counts of `uncertain`, `seenOnce`, `leftCensored` |
| GET | `/api/v1/stats/active-jobs` | | Number of jobs `active`, `delisted`, `uncertain` and `unknown` (no `lastSeen`), with the rules of `/jobs?active=`; plus `staleAfterDays` |
| GET | `/api/v1/stats/salary-bands` | optional `category`, `experienceMin` (0..50), `location` (1..10 times, literal) | p25, median, p75 of the yearly CHF salary midpoint (ranges per year or month), overall and per category; groups below 5 jobs or 3 companies without percentiles or left out |
| GET | `/api/v1/stats/salary-coverage` | | Jobs with a structured salary, with a salary text and with an hourly/daily rate, overall, per category and per month |
| GET | `/api/v1/stats/dev/role-mix` | | Dev/Architect role mix |
| GET | `/api/v1/stats/dev/top-skills` | | Top whitelist must-have skills of Dev jobs |
| GET | `/api/v1/stats/dev/top-optional-skills` | | Top whitelist optional skills of Dev jobs |
| GET | `/api/v1/stats/dev/remote-vs-onsite` | | Remote vs on-site for Dev jobs |
| GET | `/api/v1/stats/dev/remote-by-role` | | Remote share per role |
| GET | `/api/v1/stats/dev/postings-per-month` | | Dev postings per month |
| GET | `/api/v1/stats/dev/postings-per-day` | | Dev postings per day |
| GET | `/api/v1/stats/dev/employers` | | Top Dev employers |
| GET | `/api/v1/stats/dev/by-metro` | | Dev jobs per metro area |
| GET | `/api/v1/stats/dev/languages-by-metro` | | Required languages per metro area |
| GET | `/api/v1/stats/dev/skills-by-metro` | | Skills per metro area |
| GET | `/api/v1/stats/dev/mustskills/{skill}` | `{skill}` | Daily frequency in Dev jobs |
| GET | `/api/v1/stats/dev/skill-movers` | `months` 1..36 (6), or `fromA`, `toA`, `fromB`, `toB` (`YYYY-MM-DD`) | Skill share change between two windows |
| GET | `/api/v1/stats/dev/skill-share-by-month` | | Monthly skill shares |
| GET | `/api/v1/stats/dev/skill-share/{skill}` | `{skill}` | Monthly share of one skill |
| GET | `/api/v1/stats/dev/role-share-by-month` | | Monthly role shares |
| GET | `/api/v1/stats/dev/remote-share-by-month` | | Monthly remote share |
| GET | `/api/v1/stats/dev/contract-share-by-month` | | Monthly contract share |
| GET | `/api/v1/stats/dev/cohort/{cohort}/summary` | `{cohort}` = `dev` \| `architect` \| `senior` | Cohort summary |
| GET | `/api/v1/stats/dev/cohort/{cohort}/top-skills` | `{cohort}` | Top skills of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/remote` | `{cohort}` | Remote share of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/languages` | `{cohort}` | Languages of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/metros` | `{cohort}` | Metro areas of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/employers` | `{cohort}` | Employers of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/employment-types` | `{cohort}` | Employment types of the cohort |
| GET | `/api/v1/stats/dev/cohort/{cohort}/experience` | `{cohort}` | Experience distribution of the cohort |

## Metrics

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

## Grafana

docker compose provisions Grafana with the Prometheus datasource, one
[Infinity](https://grafana.com/grafana/plugins/yesoreyeram-infinity-datasource/) datasource
for the REST API (`http://app:8080/api/v1`) and three dashboards from `configs/dashboards`:
overview, Dev/Architect market and *Job Market Insights* (salary bands and coverage, new
postings, listing duration and run metrics; see [docs/grafana.md](docs/grafana.md#job-market-insights)). Log in at <http://127.0.0.1:3001> as `admin` with
`GRAFANA_ADMIN_PASSWORD`. The password is applied only to a new `grafana_data` volume; for an
existing one run
`docker compose exec grafana grafana cli admin reset-admin-password '<new-password>'`.

Adding panels, editing the dashboard JSON and upgrading from the old JSON API plugin:
[docs/grafana.md](docs/grafana.md).

## Kubernetes

The manifests in `deployments/kubernetes/` run the app (with the OpenAI processor), a single
MongoDB 7 instance and Prometheus. In short:

```bash
docker build -t job-scraper:latest .        # then load it into your cluster
kubectl create namespace job-scraper
kubectl create secret generic app-secrets -n job-scraper \
  --from-literal=OPENAI_API_KEY=CHANGE_ME --from-literal=API_TOKEN="$(openssl rand -hex 32)"
kubectl create secret generic mongodb-secrets -n job-scraper \
  --from-literal=root-username=CHANGE_ME --from-literal=root-password=CHANGE_ME \
  --from-literal=CONNECTION_STRING='mongodb://CHANGE_ME:CHANGE_ME@mongodb:27017'
make -s k8s-manifests | kubectl apply -f -
```

- The ConfigMaps are generated from `configs/config.yaml` and `prompts/`; `kubectl apply -k`
  does not work, always render with `make k8s-manifests`.
- The Secrets are created by hand and never committed (template: `secrets.example.yaml`).
  `API_TOKEN` is required; the pod does not start without it.
- The Ingress is optional and not part of the build, because GET endpoints need no token.
- `configs/config.local.yaml` is not part of the generated ConfigMap; alert profiles can be
  added as a separate ConfigMap plus `JOBSCRAPER_CONFIG_LOCAL` (optional, see the docs).

Full steps, the Ingress and the upgrade from the earlier 3-replica MongoDB:
[docs/kubernetes.md](docs/kubernetes.md).

## Operations and security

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
  [CHANGELOG.md](CHANGELOG.md).

### Listing lifecycle (firstSeen, lastSeen)

Every job records when a scrape run first and last found it among its search hits:
`firstSeen` and `lastSeen` (UTC), the search page of that last sighting (`lastSeenPage`,
1 = first page) and `source`, the scraper key. A run sets them for a new job, and for
every hit already stored it only moves `lastSeen` and `lastSeenPage` on, with one bulk
update per search page: no detail request and no LLM call. Trends by `firstSeen`
(`/stats/new-postings-per-day`) do not depend on the posting date the LLM reads from the
ad.

**What "delisted" means, and what it cannot mean.** A run only sees the search pages it
scrapes: `default_pages` × `page_size` hits of `query`, newest first (100 by default).
A job that is still online but has slid beyond these pages is not seen any more either.
Not being seen therefore proves little on its own; the page of the last sighting says
more. Each job not found for `listing_stale_after` (default `7d`) falls in one of two
sets:

- **delisted** (`/jobs?active=false`): last seen on a page well inside the window,
  `lastSeenPage <= default_pages − 1 − listing_safe_page_margin` (pages 1..3 with the
  defaults 5 and 1). It disappeared while newer jobs still came after it, so it was most
  likely taken offline.
- **uncertain** (`/jobs?active=uncertain`): last seen on the last pages of the window, on
  an unknown page (jobs saved before `lastSeenPage` existed) or by a scraper without
  config. It may just have slid beyond the scraped pages.

Jobs seen within `listing_stale_after` are listed (`active=true`). Jobs without
`lastSeen` (old jobs never found again since `backfill-seen`) are in none of the sets,
unless `verify-listings` recorded them as delisted (see below).
`/stats/active-jobs` counts the jobs of each set (and the remaining jobs without
`lastSeen` as `unknown`) with the same filters as `/jobs?active=`.
The states are derived at query time, so a job that shows up again is listed again and a
changed setting applies at once. `isActive` stays what the LLM read from the ad. This
remains a heuristic: a job that drops off the portal's ranking (not only by age) or a
portal that reorders results can still be misclassified. Scraping more pages (up to
`max_pages`) widens the window and the share of safe pages.

**Verified delistings.** `job-scraper verify-listings` settles the uncertain and unknown
jobs by asking the portal once for each detail URL (see [Reworking stored
jobs](#reworking-stored-jobs-normalize-reprocess-backfill-seen-dedupe-and-verify-listings)).
The only new stored field is `delistedAt`: a job with it counts as delisted
(`active=false`, also without `lastSeen`) whatever its `lastSeen`, unless `lastSeen` is
later (seen again after the check); a scrape run that finds the job again removes
`delistedAt`. A job the portal still serves gets `lastSeen` = time of the check (and no
`lastSeenPage`), so it is listed for `listing_stale_after` and then uncertain again until
a run or the next check finds it. "delisted" therefore means safely delisted (by the
search pages) or verified as delisted (by the portal).

`listing_stale_after` trades accuracy for robustness: shorter marks jobs as gone sooner,
but a few failed or paused runs (every 6 h by default) then delist jobs that are still
online. `7d` survives a lost weekend of runs.

`/stats/listing-duration` takes only delisted jobs last seen within `window`
(default `180d`) into its percentiles, so its numbers lag by `listing_stale_after`. The
duration ends at `lastSeen` also for verified jobs: `delistedAt` of a 404 is the time of
the check, not when the job went offline. It only counts:

- `uncertain` jobs (see above; verified ones are not uncertain);
- `seenOnce`: `lastSeen = firstSeen`, found by a single run, duration unknown;
- `leftCensored`: the ad's `postingDate` lies more than two days before `firstSeen`, so
  the job was online before the runs first saw it (e.g. jobs found when scraping started)
  and `lastSeen - firstSeen` would understate its duration.

### Structured salary

`salary` is free text ("120000-160000 CHF", "CHF 8'500 pro Monat x13", "nach Vereinbarung").
The structured fields make it comparable; `/stats/salary-bands` and
`/stats/salary-coverage` use them. Rules of the conversion (`parser.AnnualSalary`, also
applied to the LLM's amounts):

- gross per year at 100 %: month ×12, ×13 if a 13th monthly salary is stated (in the
  salary text or the benefits: "13. Monatslohn", "x13", "13th month salary"); day ×260;
  hour ×2080 (40 h × 52 weeks, paid holidays included). Without a stated period, amounts
  from 20'000 count as yearly, amounts from 1'000 below that as monthly, and a factor
  ("x13", "13 x") makes them monthly;
- a bound outside 20'000..500'000 per year drops the whole salary (a workload, a salary
  class or a mis-stated period, not a salary); a net salary ("netto", "Nettolohn", "net")
  yields no structured salary, also from the LLM: the fields are gross only;
- currencies are never converted; the parser recognises CHF (also Fr., Franken and the
  Swiss separator `'`), EUR, USD and GBP, otherwise the currency stays unknown. The salary
  bands use CHF only;
- the parser reads one amount or a range (`-`, `–`, `bis`, `to`, `à`), `k`, separators
  `'`, `’`, `,`, `.` and space, and open ranges ("ab", "from" → only `salaryMin`; "bis
  zu", "up to" → only `salaryMax`). Several amounts without a range, several periods or
  currencies are ambiguous and yield nothing: it never guesses. A bare number without
  currency, period, separator or `k` ("8001 Zürich", "ID 12345") and an amount after a
  bonus word ("Bonus bis CHF 20'000", "Prämie", "variable") are no salary;
- the LLM's amounts count only if every stated bound is written in the posting (the LLM
  input) or the `salary` text, and, if the parser reads the `salary` text, only if they
  agree with it within 10 %; otherwise the parsed value wins.

The salary bands use the midpoint `(salaryMin + salaryMax) / 2` of ranges stated per year
or month with both bounds: hourly and daily rates (often contractors) and open ranges are
left out (`salary-coverage` counts the rates). They show percentiles only for groups of
at least 5 jobs (`minGroupSize`) of at least 3 different companies (`minCompanies`), also
with filters.

### Reworking stored jobs: normalize, reprocess, backfill-seen, dedupe and verify-listings

Every job a scrape inserts keeps its source data, the JobCloud detail JSON exactly as
fetched, in the collection `job_sources`: one document per URL with `source` (scraper key),
`fetchedAt` and a SHA-256 `hash` of the data. MongoDB compresses it on disk; `/jobs`
responses do not change. Commands of the same binary rework the stored jobs after a
model, prompt or normalization change, or fill fields added later, without contacting
the portals (only `verify-listings` asks the portal, once per job). They read the same configuration as the server (`configs/config.yaml` and
environment), print a report to stdout and log to stderr. Nothing runs automatically at startup; without a command the
binary starts the server as before.

**Back up the database first** (`mongodump`), e.g. with docker compose (`jobsdb` is the
default `mongodb.database`; restore with `mongorestore --archive`):

```bash
mkdir -p backups   # git-ignored
docker compose exec -T mongodb mongodump --db jobsdb --archive > backups/jobsdb-$(date +%F).archive
```

| Command | What it does |
|---------|--------------|
| `job-scraper normalize [--dry-run] [--limit N]` | applies the current normalization rules to every stored job and writes back only what changes in `mustSkills`, `optionalSkills`, `languages`, `benefits`, `jobCategories`, `employmentType` (`workModel`/`remote` are not guessed). A job without a structured salary gets `salaryMin`/`salaryMax`, currency and period from its `salary` text if the parser can read it (`salarySource: parsed`); a stored structured salary is never overwritten. Needs no source data, so it also cleans up old jobs; idempotent. A job changed by someone else meanwhile is skipped ("changed concurrently"). `--dry-run` counts the changes and shows examples. Needs no LLM and no lock. |
| `job-scraper reprocess [--dry-run \| --preview] [--allow-empty] [--limit N] [--since DATE] [--scraper NAME]` | runs the stored source data through the configured LLM again and writes the fields the processor derives (title, description, company, location, dates, skills, categories, languages, benefits, salary and the structured salary fields, experience, education, company size, work culture, work model, remote, employment type, `isActive`, `sourceTitle`) where they changed. `_id`, `url`, `link`, `source`, `firstSeen`, `lastSeen` and any other field stay. An empty result (empty text, 0, empty list, no date) does not replace a stored value, `isActive` is only written if the source data states `is_active` and `remote` only with a work model, unless `--allow-empty`. `--limit` takes the newest source data first, `--since` (`YYYY-MM-DD` UTC or RFC 3339) filters on `fetchedAt`, `--scraper` on the scraper key (`jobsch`, `jobup`). Jobs the LLM now marks as not relevant and failed jobs stay unchanged. The structured salary fields are one group: a new structured salary replaces all five, a changed `salary` text without one removes them, otherwise they stay; a salary from the portal data (`source`) stays, and the group is not written if `salarySource` changed meanwhile (e.g. by `normalize`). `--dry-run` only counts the selected jobs (no LLM); `--preview` calls the LLM for 5 jobs (or `--limit`) and prints the changes per job without writing. |
| `job-scraper backfill-seen [--dry-run] [--limit N]` | fills `firstSeen` and `source` of jobs stored before they existed, from what the job already holds: `firstSeen` = creation time of its ObjectID (the scrape that stored it; `postingDate` if the ID holds no time), `source` = the scraper whose `base_url` the job URL starts with (the report counts jobs that match none). `lastSeen` stays empty: when an old job was last listed is unknown, so it is neither listed nor delisted until a scrape run finds it again. Only empty fields are filled; a value written meanwhile is kept ("changed concurrently"). Idempotent; no LLM, no portal request, no lock. Run it once after the update. |
| `job-scraper dedupe [--dry-run]` | removes duplicate jobs: data from before the unique index `uniq_url` may hold several jobs with the same `url`, which keeps that index from being created (startup warning "Could not ensure MongoDB indexes (existing duplicate URLs may block unique index; run job-scraper dedupe)"), lets statistics count a job more than once and leaves `SaveJob` without its duplicate check. Per URL it keeps the job with the newest `_id` (the most recent processing; among copies stored in the same second the ObjectID order decides, deterministically) and its content fields as they are, and merges only the lifecycle fields of all copies into it: `firstSeen` = the earliest, `lastSeen` = the latest together with the `lastSeenPage` of the copy that has it, `source` if the kept job has none; unset values never replace set ones. Then it deletes the other copies and creates the missing job indexes; the report says whether `uniq_url` exists now (no restart needed), and the command exits with 1 if it still does not. Jobs without `url` are counted but never touched (more than one of them also blocks the index). Every write is conditional on the lifecycle fields (`firstSeen`, `lastSeen`, `lastSeenPage`, `source`): the kept job is updated by its `_id` only if they are still as read, and each copy is deleted by its `_id` and `url` only if its own are still as read; the content fields of the copies are not checked, they are discarded by design. A URL whose jobs changed in those fields in between is skipped or left partly merged ("changed concurrently"), never loses a lifecycle value, and is finished by the next run. All duplicates are read in one aggregation (without `uniq_url` there is no index on `url`); if another job index cannot be created, the command reports it and exits with 1 too. Idempotent; no LLM, no portal request. Holds the maintenance lock like `reprocess` (refuses to start while a scrape runs). `--dry-run` takes no lock, writes nothing and reports the duplicated URLs, the jobs it would delete, the most copies per URL and 5 example URLs. |
| `job-scraper verify-listings [--dry-run] [--limit N] [--only all\|uncertain\|unknown] [--delay D]` | asks the portal once for the detail URL (`url`) of each candidate and records the answer, so `/stats/active-jobs` and `/jobs?active=` no longer depend on the search pages alone. Candidates: the `uncertain` jobs and the jobs without `lastSeen` (`--only` picks one group) of a configured scraper (`jobsch`, `jobup`; the request goes to its `base_url`, other URLs are skipped) that are not verified as delisted (no `delistedAt`, or seen again after it), newest stored first (`_id` descending), at most `--limit`. **200** with the job's detail JSON (its `job_id` or `id` equals the ID in the URL): `lastSeen` = now and `lastSeenPage` removed (no search page saw it), an outdated `delistedAt` removed; any other 200 (e.g. a block page) counts as failed. **404** with the portal's "Could not find job" error: `delistedAt` = now (a 404 without it counts as failed, so a changed API path cannot delist jobs). **410**: `delistedAt` = end of the `publication_end_date` day in Europe/Zurich (the next midnight there, in UTC; now if missing, unreadable or in the future; `lastSeen` if before it). Anything else (other status, redirect, network error) counts as failed and writes nothing. Requests go one after another, at least `--delay` apart (default `1s`; the scraper's `request_delay` if larger), with the `http_client` settings but without retrying 429; the run stops at the first **429** or after 5 failed checks or writes in a row. It exits with 1 after a stop and also after any single failed check or write (the others are recorded). Every write is conditional on `delistedAt` and `lastSeen` being unchanged since the read ("changed concurrently" otherwise). No LLM. It takes **no maintenance lock** and runs alongside scrape runs (a full run can take hours and would block every scheduled scrape with 409): a scrape only moves `lastSeen` forward and removes `delistedAt` when its sighting is not older than it, so a sighting between read and write makes the write miss, and one written later either predates the check (the portal's answer stays) or lists the job again. `--dry-run` sends no request and only counts the candidates per group. Start with `--limit` (e.g. 100) to check the answers, then run it after a few scrape runs, e.g. weekly; 1000 candidates take about 17 minutes. Report: `verify-listings: N candidates, X checked, A still listed, D delisted (404: a, 410: b), F failed, C changed concurrently`. |

```bash
go run ./cmd/scraper normalize --dry-run                  # local
go run ./cmd/scraper reprocess --dry-run --since 2026-11-01
go run ./cmd/scraper reprocess --preview --limit 3       # check the new model first
docker compose exec app /app/job-scraper normalize        # in the running container
docker compose exec app /app/job-scraper reprocess --scraper jobsch --limit 100
docker compose exec app /app/job-scraper backfill-seen --dry-run
docker compose exec app /app/job-scraper dedupe --dry-run
docker compose exec app /app/job-scraper verify-listings --dry-run
docker compose exec app /app/job-scraper verify-listings --limit 100   # first run: check the answers
```

**Load and locks.** `reprocess` loads the local LLM as hard as a large scrape: with
Ollama it takes about jobs × 30 s (1000 jobs ≈ 8 h at `ollama.concurrency: 1`). Scrapes
and reprocess therefore exclude each other through leases in the collection `locks`:

- While `reprocess` runs (also `--preview`, not `--dry-run`) it holds the lock
  `_id: "maintenance"`; so does `dedupe` (not `--dry-run`), so that no scrape run stores
  a job meanwhile. The server starts no scrape run meanwhile: scheduled runs are
  skipped with the info log "Scheduled scraping skipped, maintenance running",
  `POST /api/v1/scrape/{scraper}` answers 409. A second `reprocess` fails at once and
  names the holder.
- Every scrape run holds the lease `_id: "scrape:<key>"` until it ends. `reprocess`
  refuses to start while one is active and names the scraper; wait for the run to end.
  If MongoDB cannot take the lease, the scrape runs anyway (warning in the log).
- Leases are renewed every 30 s and expire 2 minutes after the last renewal, so after a
  crash they free themselves (an expired lock is taken over; MongoDB's TTL monitor
  deletes it within about a minute more). A holder whose renewal fails or hangs until
  expiry stops (reprocess exits with 1). To clear a lock by hand, only if nothing runs:
  `db.locks.deleteOne({_id: "maintenance"})`.
- Rarely a scrape and a reprocess start at the same moment, each take their own lock and
  each sees the other's: then both back off. The scheduled scrape tries again at its next
  run, reprocess can simply be started again.
- Lock times come from the clock of the process that writes them: run the commands on the
  same host as the server, or keep the clocks synchronised (NTP).

Run reprocess at a quiet time, try `--preview` and `--limit` first, and use `--since` or
`--scraper` to split the work.

Ctrl-C stops a command cleanly: no new job starts, jobs updated so far stay updated, the
lock is released (exit code 130); a second Ctrl-C terminates at once. Exit codes: 0 done,
1 error or failed jobs, 2 bad usage, 130 interrupted. Only jobs scraped since source data
is kept can be reprocessed; older jobs can still be normalized.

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
| `POST /scrape/...` returns 409 "maintenance" | A `reprocess` or `dedupe` holds the maintenance lock; wait for it, or see "Reworking stored jobs". |
| Startup warning "Could not ensure MongoDB indexes (existing duplicate URLs may block unique index ...)" | Old data holds several jobs with the same `url`, so `uniq_url` is missing. Back up, check with `job-scraper dedupe --dry-run`, then run `job-scraper dedupe`; it creates the index itself. |
| `POST /scrape/...` returns 401 | `API_TOKEN` is set; send `Authorization: Bearer <token>`. |
| Status shows `timeout` | The run exceeded `scrape_run_timeout`; scrape fewer pages, raise the timeout or `ollama.concurrency` (with `OLLAMA_NUM_PARALLEL`). |
| Grafana panels are empty | The app must run and MongoDB must hold jobs; see [docs/grafana.md](docs/grafana.md#troubleshooting). |
| Grafana login fails | The volume predates the password; reset it (see [Grafana](#grafana)). |
| Prometheus target down | With the app on the host instead of in compose, point `prometheus.yml` at `host.docker.internal:2112` (see the comment there). |
| `kubectl apply -k` fails | Expected; use `make -s k8s-manifests \| kubectl apply -f -`. |

Inspect the data directly with `mongosh "mongodb://127.0.0.1:27018/jobsdb"` and
`db.jobs.findOne()`. Raise `LOGGING_LEVEL=debug` to see every LLM request.

## License

GPL v3, see [LICENSE](LICENSE).
