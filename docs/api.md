# API details

The route table lives in the [README](../README.md#api-reference). This page describes the
behaviour behind it. All examples assume the API on `http://127.0.0.1:8080`.

## Conventions

- Responses are JSON. An empty result is `[]` (or `{}`), never `null`.
- Every error is JSON with `Content-Type: application/json`:

  ```json
  {"error": "limit must be between 1 and 500", "code": "VALIDATION_ERROR"}
  ```

  | Status | `code` |
  |--------|--------|
  | 400 | `VALIDATION_ERROR` |
  | 401 | `UNAUTHORIZED` (also sends `WWW-Authenticate: Bearer realm="job-scraper"`) |
  | 404 | `NOT_FOUND` (also for unknown routes) |
  | 405 | `METHOD_NOT_ALLOWED` |
  | 409 | `CONFLICT` |
  | 500 | `INTERNAL_ERROR` (details only in the log) |
  | 503 | `SERVICE_UNAVAILABLE` |

- Responses under `/api/v1` carry the header `API-Version: v1`.
- **Authentication:** with `api.token` / `API_TOKEN` set, every state-changing request
  (anything but GET, HEAD and OPTIONS) needs `Authorization: Bearer <token>`, else 401.
  GET endpoints are always open. The comparison is constant-time.

## Jobs

### `GET /api/v1/jobs`

One page of jobs as a JSON array, **without** the `description` field
(`GET /api/v1/jobs/{id}` returns the full document). The header `X-Total-Count` holds the
number of all jobs.

| Parameter | Values | Default |
|-----------|--------|---------|
| `limit` | 1..500 | 50 |
| `skip` or `offset` | >= 0 (not both) | 0 |
| `sort` | `-postingDate` (newest first) or `postingDate` | `-postingDate` |

Invalid or repeated parameters return 400. Ties are ordered by `_id`.

```bash
curl -i "http://127.0.0.1:8080/api/v1/jobs?limit=100&skip=200"
```

Each job carries `url` (the portal API URL, the unique key) and `link` (the public posting
page on jobs.ch or jobup.ch).

### `GET /api/v1/jobs/{id}` and `/api/v1/jobs/urls`

`{id}` must be a 24-character hex ObjectID (else 400); an unknown ID returns 404.
`/jobs/urls` returns the URLs of all stored jobs.

## Scrape runs

### `POST /api/v1/scrape/{scraper}?pages=N`

Starts a run of `jobsch` or `jobup` in the background.

| Status | When |
|--------|------|
| 202 | run accepted: `{"message":"Scraping job started","pages":"2","scraper":"jobsch"}` |
| 400 | `pages` is not an integer between 1 and the scraper's `max_pages` |
| 401 | token configured but missing or wrong |
| 404 | unknown scraper |
| 409 | the same scraper is already running (scheduled or API-triggered); other scrapers may run in parallel |
| 409 | a maintenance command (`job-scraper reprocess`) holds the maintenance lock; no scraper starts until it has finished |
| 503 | the service is shutting down; see `Retry-After` |

Without `pages` the run scrapes the scraper's `default_pages`. Every run is cancelled after
`scrape_run_timeout`.

### `GET /api/v1/scrapers/status`

The current or last run of every scraper (scheduled or API-triggered). The counts grow while
a run is going on.

```json
[{"name": "jobsch", "status": "CompletedWithErrors", "pages": 1,
  "jobs": 4, "total_jobs": 20, "saved": 4, "skipped_known": 9, "skipped_non_it": 2,
  "failed": 5, "started_at": "2026-12-07T18:00:00Z",
  "finished_at": "2026-12-07T18:09:12Z", "error": "partial failure"}]
```

| Field | Meaning |
|-------|---------|
| `status` | `Running`, `Completed`, `CompletedWithErrors`, `Failed` or `Cancelled` |
| `total_jobs` | jobs found: search hits with a job ID |
| `saved` | processed and saved; `jobs` holds the same value and stays for compatibility |
| `skipped_known` | already in the database, not fetched or processed again |
| `skipped_non_it` | the LLM answered `{"relevant": false}` (clearly non-IT posting, apprenticeship, internship) |
| `failed` | lost to a failed detail fetch, an LLM or storage error (including an LLM result without a title), or a panic; a job dropped by a cancellation does not count |
| `error` | category only: `storage error`, `scrape failed`, `partial failure`, `all jobs failed`, `cancelled`, `cancelled: shutdown`, `timeout`; details are logged |

Once a run has ended, `total_jobs = saved + skipped_known + skipped_non_it + failed`.

**How the end state is decided.** The *relevant* jobs are
`total_jobs - skipped_known - skipped_non_it`. From `scrape_failure_min_jobs` (default 5)
relevant jobs on, a run whose share `failed / relevant` exceeds `scrape_failure_threshold`
(default 0.2) ends as `CompletedWithErrors` (`partial failure`), or as `Failed`
(`all jobs failed`) if it saved no job. With fewer relevant jobs (e.g. 40 hits, 39 already
stored, 1 failed) any failed job means `CompletedWithErrors`, never `Failed`. A run that was
aborted (too many consecutive fetch failures), cancelled, timed out or panicked keeps its own
state and category. Every run ends with the info log line `Scrape run finished` with all
counts; `CompletedWithErrors` is logged as a warning, only `Failed` as an error.

## Statistics

- `companySize` and `yearsOfExperience` are 0 when a posting does not state them. The
  statistics treat 0 (and a missing value) as unknown and leave it out of size/experience
  buckets and averages. In `/stats/company-size-distribution` such jobs form the category
  `Unknown`; `/stats/companies-by-size` reports `companySize: null` for a company without any
  known size; the cohort summary reports `avgExperienceYears: null` without known values.
- `/stats/avg-salary-by-education` averages only salaries that are a plain number.
- Skill path parameters (`{skill}`) are matched literally and case-insensitively, so `C++`,
  `C#` and `.NET` work (URL-encode them: `C%2B%2B`, `C%23`).
- `/stats/dev/*` covers the Dev/Architect role family and a whitelist of technical skills.
  `{cohort}` is `dev` (also `all`), `architect` or `senior`; anything else returns 400.
- `/stats/companies-by-size/{sizeType}`: `small`, `medium` or `large`; anything else
  returns 400.

### `GET /api/v1/stats/location-count`

Counts jobs whose location contains any `q` (case-insensitive, literal). 1 to 10 `q`
parameters of 1 to 100 characters each; anything else returns 400.

```bash
curl "http://127.0.0.1:8080/api/v1/stats/location-count?q=zurich&q=z%C3%BCrich"
# {"count":123}
```

### `GET /api/v1/stats/dev/skill-movers`

Whitelist skill shares of Dev jobs, late window vs early window.

- `months` (1..36, default 6): the last N months up to today (UTC) vs the N months before;
- or all four of `fromA`, `toA`, `fromB`, `toB` (`YYYY-MM-DD`, `to` exclusive) instead of
  `months`; `from` must be before `to`.

`lowConfidence` is true if either window has fewer than 80 Dev jobs. If a window has no Dev
job at all, `direction` is `"unknown"` and `deltaPp` (and that window's share) is `null`.

```bash
curl "http://127.0.0.1:8080/api/v1/stats/dev/skill-movers?months=12"
```
