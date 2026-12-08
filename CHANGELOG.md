# Changelog

All notable changes to this project are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); the project has no tagged
releases yet.

## [Unreleased]

### Breaking changes

Read these before you update an existing installation.

- **Go 1.27** is required to build (was 1.23).
- **`scrape_run_timeout` is required.** A custom `config.yaml` without it fails at startup
  with `required configuration field missing: scrape_run_timeout`. Add `scrape_run_timeout: 2h`
  or set `SCRAPE_RUN_TIMEOUT`.
- **Durations need a unit.** `scrape_run_timeout`, `http_client.*`, `scrapers.*.request_delay`,
  `ollama.timeout`, `openai.timeout` and `ollama.keep_alive` reject a bare number (`20` →
  `20s`).
- **Configuration is YAML defaults plus env overrides only.** `${VAR}` placeholders in
  `config.yaml` are not expanded (they never were) and the hardcoded fallbacks in code are
  gone; missing or invalid values now stop the app. `logging.file` was removed. The
  Kubernetes variable `SCRAPER_JOBSCH_BASE_URL` is now `SCRAPERS_JOBSCH_BASE_URL`.
- **`ollama.keep_alive` no longer reads `OLLAMA_KEEP_ALIVE`** (that belongs to the Ollama
  server); use `JOBSCRAPER_OLLAMA_KEEP_ALIVE`.
- **docker compose: `GRAFANA_ADMIN_PASSWORD` is required** (compose aborts without it; no
  `admin/admin` fallback) and anonymous Grafana access is off. An existing `grafana_data`
  volume keeps its old password until you reset it (see [docs/grafana.md](docs/grafana.md)).
- **docker compose: Grafana 13.3** (was 11.2) with Infinity 4.1.8 (was 3.7.1). Grafana
  migrates the `grafana_data` volume on first start and 11.2 cannot open it afterwards; back
  it up first ([docs/grafana.md](docs/grafana.md#upgrading-grafana)). The plugin is now
  installed with `GF_PLUGINS_PREINSTALL_SYNC` (`GF_INSTALL_PLUGINS` is deprecated).
- **docker compose: all ports are bound to `127.0.0.1`** (API 8080, metrics 2112, MongoDB
  27018, Prometheus 9090, Grafana 3001). Use an SSH tunnel or an authenticating reverse proxy
  for remote access.
- **`GET /api/v1/jobs` is paginated:** default 50 jobs, at most 500 (`limit`, `skip`/`offset`,
  `sort`), newest first, **without the `description` field**; the total is in
  `X-Total-Count`. Use `GET /api/v1/jobs/{id}` for the full document. Clients that expected
  the whole collection must page.
- **JSON error format:** every error is `{"error": "...", "code": "..."}` with
  `Content-Type: application/json` (was plain text). Empty results are `[]` (was `null`).
  An invalid job ID and an unknown `sizeType` return 400 (was 500).
- **`POST /api/v1/scrape/{scraper}`:** without `pages` a run scrapes `default_pages` (was 1);
  an invalid `pages` returns 400 (was silently replaced by 1; values above `max_pages` were
  accepted); a second start while the scraper runs returns 409; during shutdown 503 with
  `Retry-After`. With `API_TOKEN` set the request needs `Authorization: Bearer <token>`.
- **`/api/v1/scrapers/status`:** `total_jobs` now counts all jobs found (search hits),
  not only the jobs fetched, and grows during the run; the status of finished runs is kept.
  The `error` field holds only a category; details are logged.
- **Metrics renamed or removed:** `jobscraper_processor_openai_tokens_total` →
  `jobscraper_processor_tokens_total{processor,model,type}` (now for every provider); the
  never-set
  `jobscraper_basic_*` metrics were removed. Update dashboards and alerts.
- **Kubernetes:**
  - `kubectl apply -k` no longer works; render with `make -s k8s-manifests | kubectl apply -f -`
    (ConfigMaps are generated from `configs/` and `prompts/`).
  - The Secrets are no longer part of the manifests (the demo `secrets.yaml` is gone); create
    `app-secrets` and `mongodb-secrets` by hand.
  - `API_TOKEN` is required in `app-secrets`; the pod does not start without it.
  - MongoDB runs as **1 replica** with `mongo:7` (was 3 independent instances of
    `mongo:6.0`). Export the data of `mongodb-1`/`mongodb-2` before applying; see
    [docs/kubernetes.md](docs/kubernetes.md#upgrading-from-the-earlier-manifests).
  - The Ingress is no longer applied by default.
- **Grafana** uses the Infinity datasource instead of the deprecated JSON API plugin; the old
  `v1 ...` datasources are deleted on start-up and `scripts/manage_grafana_v1_datasources.sh`
  is gone. Dashboards saved under another UID must be re-imported.

### Added

- Command `job-scraper verify-listings [--dry-run] [--limit N] [--only all|uncertain|unknown]
  [--delay D]`: asks the portal once for the detail URL of the uncertain jobs and the jobs
  without `lastSeen` and records the answer without an LLM: 404 (with the portal's
  job-not-found error) and 410 set the new job field `delistedAt` (time of the check, or
  the end of the `publication_end_date` day in Europe/Zurich for a 410); 200 with the
  job's own detail JSON sets `lastSeen` to the time of the check and removes
  `lastSeenPage`. At most one request per second and portal by default (or the
  scraper's `request_delay`), no retry of 429; it stops at the first 429 or after 5
  failed checks or writes in a row and exits with 1 after any failed check. Writes are
  conditional (`delistedAt` and `lastSeen` unchanged); it takes no maintenance lock and
  runs alongside scrape runs. New partial index `delisted_at`. See
  [docs/job-data.md](docs/job-data.md#listing-lifecycle-firstseen-lastseen) and
  [docs/maintenance.md](docs/maintenance.md#verify-listings).
- Command `job-scraper dedupe [--dry-run]`: keeps one job per URL (the newest `_id`),
  merges `firstSeen` (earliest), `lastSeen` with its `lastSeenPage` (latest) and a missing
  `source` from the other copies, deletes them and creates the unique index `uniq_url`
  again without a restart. Writes are conditional on the lifecycle fields (a job whose
  lifecycle fields changed meanwhile is skipped and counted as "changed concurrently";
  content fields of the copies are discarded), jobs without `url` are never touched, and it holds
  the maintenance lock like `reprocess`. The startup warning about the missing unique
  index now points to it. See [docs/maintenance.md](docs/maintenance.md#dedupe).
- Grafana dashboard *Job Market Insights* (`configs/dashboards/job_market_insights.json`,
  provisioned, default range 90 days): salary bands overall and per category with the
  variables category, minimum experience and location (empty = no filter), salary
  coverage overall, per category and per month, jobs per listing state (active, delisted,
  uncertain, without `lastSeen`), new postings per day, listing duration
  with its uncertain/seen-once/left-censored counts, and run, LLM and alert metrics from
  Prometheus. See [docs/grafana.md](docs/grafana.md#job-market-insights).
- Local config overrides: an optional, git-ignored `configs/config.local.yaml` next to
  `config.yaml` (or the file named by `JOBSCRAPER_CONFIG_LOCAL`, which must exist) is merged
  over `config.yaml` at startup. Mappings merge key by key, lists such as `alerts.profiles`
  replace the base list, env variables still win, and secrets are rejected there as well.
  Personal alert profiles belong there (template: `configs/config.local.example.yaml`).
  The file is never copied into the image; docker compose mounts `./configs` read-only at
  `/app/configs`.
- Job alerts: saved searches in `alerts.profiles` (`configs/config.yaml`, no API) by
  scraper, category, skills (`mustSkills` all, `anySkills` one; synonyms via the skill
  taxonomy), location and title substrings, `workModel`, `salaryMinCHF` (structured CHF
  salary, optionally `includeWithoutSalary`) and `experienceMax`; invalid profiles stop the
  app at startup. After every scrape run the newly saved jobs that match are sent as one
  message per profile (at most `alerts.max_items`, then "and N more") to ntfy
  (`ALERTS_NTFY_TOPIC`, optional `ALERTS_NTFY_TOKEN`) and/or a JSON webhook
  (`ALERTS_WEBHOOK_URL`, optional `ALERTS_WEBHOOK_SECRET`). Off by default. Each job is
  reported at most once per profile and channel (collection `alerts_sent`, TTL 90 days;
  nothing is delivered later); send failures are retried (webhook: network, 429, 5xx;
  ntfy only where nothing was published: connection errors, 429, 503), logged and counted
  but never fail the run. Redirects are not followed; channel URLs are logged without path
  and query. Kubernetes reads the alert variables from optional keys of `app-secrets`. New command
  `job-scraper alerts test --profile NAME [--dry-run] [--days N]`; new metrics
  `jobscraper_alerts_matched_total` and `jobscraper_alerts_sent_total`.
- Structured salary: jobs carry `salaryMin`/`salaryMax` (gross per year at 100 %),
  `salaryCurrency`, `salaryPeriod` and `salarySource` (`source`, `llm`, `parsed`) next to
  the free-text `salary`. The LLM schema gets `salaryAmountMin`/`salaryAmountMax`,
  `salaryCurrency` and `salaryPeriod` (only stated amounts, never estimates; they count
  only if written in the posting and within 10 % of the parsed salary text); a
  deterministic parser (`internal/parser/salary.go`) reads the salary text as fallback
  (Swiss separators, `k`, ranges, month ×12/×13, day ×260, hour ×2080, plausibility
  bounds 20'000..500'000 a year, no currency conversion; net amounts, bonuses and bare
  numbers are no salary). `job-scraper normalize` backfills the structured salary of
  stored jobs from their text; `reprocess` replaces or removes the salary fields as one
  group.
- `GET /api/v1/stats/salary-bands` (p25, median, p75 of the yearly CHF salary midpoint,
  overall and per category, ranges per year or month only, filters `category`,
  `experienceMin`, `location`; groups below 5 jobs or 3 companies without percentiles or
  left out) and `GET /api/v1/stats/salary-coverage` (share of jobs with a salary, hourly
  and daily rates counted separately, overall, per category and per month).
- Listing lifecycle: every job records `source` (scraper key), `firstSeen`, `lastSeen`
  (UTC; first and last time a scrape run found it among its search hits) and
  `lastSeenPage`. Known hits only get a new `lastSeen`/`lastSeenPage`, one bulk update per
  search page, without detail request or LLM call. New config keys `listing_stale_after`
  (default `7d`) and `listing_safe_page_margin` (default `1`): a job unseen for longer
  counts as delisted only if it was last seen well inside the scraped pages, otherwise
  as uncertain; derived at query time.
- `GET /api/v1/jobs` accepts `active=true|false|uncertain` and `sort` by `[-]lastSeen`
  and `[-]firstSeen`; new indexes `last_seen_id` and `first_seen_id`.
- `GET /api/v1/stats/new-postings-per-day` (by `firstSeen`, days in Europe/Zurich) and
  `GET /api/v1/stats/listing-duration?window=180d` (median, p75, p90 of the listing
  duration of safely delisted jobs from 0.1-day histograms, overall and per category;
  uncertain, seen-once and left-censored jobs only counted).
- `GET /api/v1/stats/active-jobs`: number of jobs `active`, `delisted`, `uncertain` and
  `unknown` (no `lastSeen`) plus `staleAfterDays`, counted in one aggregation with the
  filters of `GET /api/v1/jobs?active=`.
- Command `job-scraper backfill-seen [--dry-run] [--limit N]`: fills `firstSeen` and
  `source` of jobs stored before they existed (ObjectID time, base URL; `lastSeen` stays
  unknown); no LLM, idempotent. `reprocess` never writes the lifecycle fields.
- OpenAPI 3.1 description of the REST API in `docs/openapi.yaml`: every route with its
  parameters (types, bounds, defaults), response schemas, error format, status codes,
  `X-Total-Count`, `Retry-After` and the optional bearer token. A unit test fails when a
  route and the spec drift apart.
- The source data of every job a scrape inserts (the JobCloud detail JSON as fetched) is
  kept in the new collection `job_sources` (unique `url`, `source`, `fetchedAt`, `hash`),
  so jobs can be processed again without the portal. Job documents and `/jobs` are
  unchanged.
- Command `job-scraper normalize [--dry-run] [--limit N]`: applies the current skill,
  language, benefit, category and employment type normalization to stored jobs, also old
  ones without source data.
- Command `job-scraper reprocess [--dry-run | --preview] [--allow-empty] [--limit N]
  [--since DATE] [--scraper NAME]`: runs stored source data through the configured LLM
  again and writes the changed fields the processor derives (keeps `_id`, `url`, `link`
  and other fields; empty results do not replace stored values unless `--allow-empty`);
  `--preview` shows the changes without writing; stops cleanly on Ctrl-C. Back up with
  `mongodump` before either command; with Ollama, reprocess takes about jobs × 30 s. See
  [docs/maintenance.md](docs/maintenance.md). Without a command the binary starts the server as
  before; an unknown command exits with 2.
- Scrapes and `reprocess` exclude each other through leases in the new collection
  `locks` (TTL index): while `reprocess` runs, scheduled scrapes are skipped and
  `POST /api/v1/scrape/{scraper}` returns 409; while a scrape runs, `reprocess` refuses to
  start. A lease of a crashed process expires after 2 minutes.
- `ollama.keep_alive` (default `30m`, env `JOBSCRAPER_OLLAMA_KEEP_ALIVE`) keeps the model
  loaded between jobs; reasoning is disabled via `reasoning_effort: "none"`.
- `ollama.concurrency` / `openai.concurrency`: a limit of LLM requests in flight, shared by
  all scrapers; the request timeout starts only once a slot is free.
- Shared outbound HTTP client for the scrapers with honest User-Agent, per-attempt timeout,
  retries with backoff and `Retry-After`, `request_delay` per portal and a circuit breaker
  (`max_consecutive_failures`). New keys `http_client.*` and `scrapers.*.request_delay`,
  `scrapers.*.max_consecutive_failures`, `scrapers.*.query`, `scrapers.*.page_size`.
- Optional bearer token `api.token` / `API_TOKEN` for state-changing endpoints.
- `scrape_run_timeout`, `scrape_failure_threshold` and `scrape_failure_min_jobs`.
- Run status `CompletedWithErrors` and the counts `saved`, `skipped_known`,
  `skipped_non_it`, `failed` in `/api/v1/scrapers/status`.
- `GET /api/v1/stats/location-count?q=...`.
- `GET /api/v1/stats/dev/skill-movers` accepts `months` or explicit windows
  (`fromA`, `toA`, `fromB`, `toB`).
- Each job stores `link`, the public posting page.
- Metrics: `jobscraper_scraper_run_duration_seconds`,
  `jobscraper_scraper_job_results_total`, `jobscraper_processor_*` (duration, errors,
  retries, tokens, slot wait, in flight). Logs `Scrape run finished` and
  `Scrape run LLM summary` per run.
- Graceful shutdown on SIGINT/SIGTERM (running scrapes end as `Cancelled`).
- `make check`, `make lint`, `make sec-check`, `make k8s-manifests`; golangci-lint config;
  GitHub Actions CI (build, vet, unit tests, golangci-lint, govulncheck, integration tests).
- Provisioned Grafana: Infinity datasource for the API, Prometheus, both dashboards.
- Structured LLM output: `processor.structured_output` (default `true`, env
  `PROCESSOR_STRUCTURED_OUTPUT`) sends the result's JSON schema as `response_format`
  `json_schema` (strict). An endpoint that rejects it with a 400 is retried once with
  `json_object`, which is then kept for the rest of the process.
- New job field `workModel` (`onsite`, `hybrid`, `remote`). `remote` keeps its meaning
  "remote work possible" (true for hybrid and remote jobs).
- Normalisation of every LLM result after parsing: canonical single skills from a skill
  taxonomy (synonyms, versions, compounds, filler phrases), spoken languages moved from the
  skills to `languages` (English names), duplicates removed, `employmentType` mapped to
  `full-time`/`part-time`/`contract`/`internship`/`temporary`, lists stored as `[]` instead of
  `null`. Stored jobs are not rewritten.
- Documentation: [docs/api.md](docs/api.md), [docs/grafana.md](docs/grafana.md),
  [docs/kubernetes.md](docs/kubernetes.md), [docs/development.md](docs/development.md).

### Changed

- Documentation moved from the README into topic files under `docs/` (index:
  [docs/README.md](docs/README.md)): configuration, alerts, API routes (now in
  `docs/api.md`), stored job data, maintenance commands, metrics, operations and
  troubleshooting, architecture and local development. The README is now a short overview
  with quickstart, command list and links.
- Listing states: a job with `delistedAt` (set by `verify-listings`) counts as delisted
  in `/jobs?active=false` and `/stats/active-jobs`, whatever its `lastSeen`, unless it was
  seen again later (`lastSeen > delistedAt`); it is no longer `uncertain` or `unknown`,
  and `/stats/listing-duration` measures it instead of counting it as `uncertain`. A scrape
  run that finds such a job again removes `delistedAt`. The stats response shapes are
  unchanged; job documents (and `GET /jobs` items) gain `delistedAt`. Without
  `verify-listings` runs the numbers are the same as before.

- The time series `/stats/job-postings-per-day`, `/stats/job-postings-per-month`,
  `/stats/job-postings-trend`, `/stats/technology-trends` and
  `/stats/mustskills|optionalskills/{skill}` leave out jobs without `postingDate` instead of
  returning a bucket with a `null` day or month (Grafana 13 rejects such rows; the `/stats/dev/`
  series already did this).
- **Breaking for dashboards and alert rules:** the `scraper` label of
  `jobscraper_scraper_errors_total`, `jobscraper_scraper_operation_duration_seconds` and
  `jobscraper_scraper_jobs_total` is now the config key (`jobsch`, `jobup`) instead of the
  display name (`Jobs.ch`, `Jobup.ch`), as in the run metrics
  (`jobscraper_scraper_run_duration_seconds`, `jobscraper_scraper_job_results_total`).
  Queries such as `{scraper="Jobs.ch"}` need `{scraper="jobsch"}`; the old series stop.
- Grafana overview: the three location panels with fixed places are replaced by one
  *Postings by location* panel for the terms in the new *Location* variable
  (comma-separated, empty by default); the dashboard links to *Job Market Insights*.
- Default Ollama model `qwen3.8:27b` (was `qwen2.5:7b`) with `timeout: 300s` (was `120s`)
  and `concurrency: 1`. The 27B model is much heavier; see
  [docs/configuration.md](docs/configuration.md#llm-resource-use) for smaller options.
  Ollama stays the default processor, OpenAI is optional (`PROCESSOR_TYPE=openai`).
- The LLM gets compact plain text instead of raw portal JSON; source data (company, place,
  dates, title) wins over the LLM answer, and odd or missing LLM fields no longer drop a job.
- An LLM result without a title counts as failed; only an explicit `{"relevant": false}`
  skips a job.
- Statistics treat a company size or experience of 0 as unknown (new `Unknown` bucket in
  `/stats/company-size-distribution`, `null` averages); salary averages use numeric values
  only.
- LLM retries: one retry for connection errors, 5xx and 429; timeouts are not retried.
- The extraction prompt asks for one canonical English name per skill, no sentences or
  spoken languages in the skill lists, short `description`/`workCulture`, enum values for
  `employmentType` and `workModel` and compact single-line JSON (fewer output tokens).
- `/stats/employment-types` groups case-insensitively (`Full-time` and `full-time` are one
  row).
- Contract statistics (`/stats/dev/contract-share-by-month`, cohort summaries) also count
  `temporary`, the normalised form of "befristet", which counted before.
- `/stats/mustskills/{skill}`, `/stats/optionalskills/{skill}` and
  `/stats/dev/mustskills/{skill}` match the skill's synonyms too (`golang` finds `Go` and
  older `golang` entries).
- Docker image: Go 1.27 build, pinned Alpine runtime, non-root user, health check.
- Kubernetes: pinned images, hardened app pod (non-root, read-only root filesystem).

### Fixed

- `/stats/top-skills`, `/stats/top-optional-skills`, `/stats/technology-trends`,
  `/stats/job-requirements-by-location` and `/stats/skills-by-experience-level` listed case
  variants of one skill separately (`Project management` and `Project Management`, from
  jobs stored before the skill normalisation). They now count skills case-insensitively
  and return the canonical name of a known skill, otherwise its most frequent spelling;
  the response shape is unchanged. `normalize` is not needed for this.
- A scrape run in which no search page could be fetched (portal unreachable, DNS error,
  5xx after the retries) ended as `Completed` with 0 jobs; it now ends as `Failed`
  (`scrape failed`). `GET /api/v1/scrapers/status` reports lost search pages in the new
  field `failed_pages`.
- `GET /api/v1/jobs/urls` was answered by `/jobs/{id}`.
- Skill path parameters are escaped in MongoDB regex queries (`C++`, `C#`, `.NET` work;
  no regex injection).
- `jobs_by_category` stayed empty; scraper metrics were not recorded on the paging path.
- Scrape runs report aborts, timeouts, shutdowns and panics accurately; a panic no longer
  leaks workers.
- `/stats/dev/skill-movers` compared against a fixed 2024 window.
- API server shutdown no longer times out on idle connections.

### Security

- Ports bound to loopback, required Grafana password, optional API token (required in
  Kubernetes), no demo secrets in the repository, hardened container and pod.
