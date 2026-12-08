# API reference

Base path `/api/v1` (except `/health`). All responses are JSON; errors are
`{"error": "...", "code": "..."}`. Machine-readable contract (OpenAPI 3.1, parameters and response
schemas, usable for generated clients): [openapi.yaml](openapi.yaml); a unit test
keeps its paths in line with the registered routes.

This page lists the routes and describes the behaviour behind them. All examples assume
the API on `http://127.0.0.1:8080`.

## Routes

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

Job alerts (saved searches) are configured in `config.yaml` only and add no endpoint; see
[Job alerts](alerts.md).

## Jobs

### `GET /api/v1/jobs`

One page of jobs as a JSON array, **without** the `description` field
(`GET /api/v1/jobs/{id}` returns the full document). The header `X-Total-Count` holds the
number of all jobs.

| Parameter | Values | Default |
|-----------|--------|---------|
| `limit` | 1..500 | 50 |
| `skip` or `offset` | >= 0 (not both) | 0 |
| `sort` | `postingDate`, `lastSeen` or `firstSeen`; with a leading `-` newest first | `-postingDate` |
| `active` | `true`: still listed (`lastSeen` within `listing_stale_after` of now); `false`: safely delisted, or verified as delisted by `verify-listings` (`delistedAt`); `uncertain`: not seen lately, but last seen near the end of the scraped pages or on an unknown page (see [Listing lifecycle](job-data.md#listing-lifecycle-firstseen-lastseen)) | all jobs |

Invalid or repeated parameters return 400. Ties are ordered by `_id`. With `active`,
`X-Total-Count` counts the matching jobs. Jobs without `lastSeen` (stored before it
existed, or old jobs never found again) match no `active` value unless `verify-listings`
recorded them as delisted (`active=false`), and sort last with `-lastSeen`/`-firstSeen`.

```bash
# jobs taken offline (not seen for listing_stale_after, last seen well inside the
# scraped pages), most recently seen first
curl -i "http://127.0.0.1:8080/api/v1/jobs?active=false&sort=-lastSeen&limit=20"
```

```bash
curl -i "http://127.0.0.1:8080/api/v1/jobs?limit=100&skip=200"
```

A job with a structured salary carries `salaryMin`/`salaryMax` (gross per year at 100 %,
missing = bound unknown), `salaryCurrency`, `salaryPeriod` (how the posting stated it) and
`salarySource` (`source`, `llm` or `parsed`) next to the free text `salary`; see
[Structured salary](job-data.md#structured-salary).

Each job carries `url` (the portal API URL, the unique key) and `link` (the public posting
page on jobs.ch or jobup.ch), and, once scraped or backfilled, `source` (scraper key),
`firstSeen` and `lastSeen` (UTC; when a scrape run first and last found it among its
search hits). `isActive` is the value the LLM read from the ad, not the listing status.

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
  "failed": 5, "failed_pages": 0, "started_at": "2026-12-07T18:00:00Z",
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
| `failed_pages` | search pages that could not be fetched (portal unreachable, DNS error, 5xx after the retries); a page lost to a cancellation does not count |
| `error` | category only: `storage error`, `scrape failed`, `partial failure`, `all jobs failed`, `cancelled`, `cancelled: shutdown`, `timeout`; details are logged |

Once a run has ended, `total_jobs = saved + skipped_known + skipped_non_it + failed`.

**How the end state is decided.** The *relevant* jobs are
`total_jobs - skipped_known - skipped_non_it`. From `scrape_failure_min_jobs` (default 5)
relevant jobs on, a run whose share `failed / relevant` exceeds `scrape_failure_threshold`
(default 0.2) ends as `CompletedWithErrors` (`partial failure`), or as `Failed`
(`all jobs failed`) if it saved no job. With fewer relevant jobs (e.g. 40 hits, 39 already
stored, 1 failed) any failed job means `CompletedWithErrors`, never `Failed`. A run that was
aborted (too many consecutive fetch failures), cancelled, timed out or panicked keeps its own
state and category. A run in which **no** search page could be fetched ends as `Failed`
(`scrape failed`) instead of `Completed` with 0 jobs; if only some pages failed, the run
goes on with the others, the end state follows the rules above and the lost pages show in
`failed_pages`. An empty first page (no hits) counts as fetched. Every run ends with the info log line `Scrape run finished` with all
counts; `CompletedWithErrors` is logged as a warning, only `Failed` as an error.

## Statistics

- `companySize` and `yearsOfExperience` are 0 when a posting does not state them. The
  statistics treat 0 (and a missing value) as unknown and leave it out of size/experience
  buckets and averages. In `/stats/company-size-distribution` such jobs form the category
  `Unknown`; `/stats/companies-by-size` reports `companySize: null` for a company without any
  known size; the cohort summary reports `avgExperienceYears: null` without known values.
- `/stats/avg-salary-by-education` averages only salary texts that are a plain number; it
  does not use the structured salary (see `/stats/salary-bands`).
- `/stats/top-skills`, `/stats/top-optional-skills`, `/stats/technology-trends`,
  `/stats/job-requirements-by-location` and `/stats/skills-by-experience-level` count skills
  case-insensitively: jobs stored before the skill normalisation may hold `Project management`
  and `Project Management`, which count as one skill. The name returned is the canonical name
  from the skill taxonomy if the skill is one (`java` -> `Java`), otherwise its most frequent
  spelling (over all rows of the response; equal counts: the first in byte order). Synonyms
  (`golang`, `Go`) stay separate entries.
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

### `GET /api/v1/stats/new-postings-per-day`

Jobs per calendar day in Europe/Zurich (as posting dates are normalised) of `firstSeen`,
the day a scrape run first found them, oldest first. Unlike `/stats/job-postings-per-day`
(by `postingDate`, as the LLM read it from the ad) it does not depend on the ad's stated
date. Jobs without `firstSeen` are left out.

```json
[{"day": "2026-12-06", "count": 41}, {"day": "2026-12-07", "count": 37}]
```

### `GET /api/v1/stats/listing-duration`

How long jobs stayed listed: `lastSeen - firstSeen` in days, for the jobs that are
delisted (see `active=false`) and were last seen within `window` before `cutoff`
(`since <= lastSeen < cutoff`, `cutoff` = now − `listing_stale_after`). Overall and per
category (a job counts in each of its categories; most jobs first). MongoDB groups the
durations into 0.1-day buckets; median, 75th and 90th percentile are interpolated
between the closest ranks of that histogram and rounded to one decimal; they are `null`
without jobs.

| Parameter | Values | Default |
|-----------|--------|---------|
| `window` | whole days (`90d`) or a duration with unit (`36h`), 1d..3650d | `180d` |

```bash
curl "http://127.0.0.1:8080/api/v1/stats/listing-duration?window=90d"
```

```json
{"staleAfterDays": 7, "windowDays": 180,
 "since": "2026-06-03T18:00:00Z", "cutoff": "2026-11-30T18:00:00Z",
 "uncertain": 57, "seenOnce": 12, "leftCensored": 140,
 "count": 380, "medianDays": 16.3, "p75Days": 24.8, "p90Days": 33.1,
 "byCategory": [
   {"category": "SOFTWARE_DEVELOPER", "count": 211, "medianDays": 17.0, "p75Days": 25.5, "p90Days": 34.2},
   {"category": "DEVOPS_ENGINEER", "count": 64, "medianDays": 14.1, "p75Days": 21.0, "p90Days": 30.4}]}
```

| Field | Meaning |
|-------|---------|
| `count` | delisted jobs (safely or verified by `verify-listings`) with a known duration, the base of the percentiles |
| `uncertain` | not seen since `cutoff`, but last seen near the end of the scraped pages or on an unknown page, and not verified as delisted by `verify-listings`: maybe still online |
| `seenOnce` | delisted, `lastSeen = firstSeen` (found by one run only): duration unknown |
| `leftCensored` | delisted, but `postingDate` more than two days before `firstSeen`: online before the runs first saw it, so the duration would be too short |
| `since`, `cutoff` | bounds of `lastSeen` of the jobs looked at |

Only the first class that applies counts (uncertain, seenOnce, leftCensored). The numbers
lag by `listing_stale_after`; see [Listing lifecycle](job-data.md#listing-lifecycle-firstseen-lastseen) for the limits of the
classification.

### `GET /api/v1/stats/active-jobs`

The number of jobs per listing state now, with the same filters as the `active`
parameter of `GET /api/v1/jobs` (`listing_stale_after`, `listing_safe_page_margin` and
the `default_pages` of each scraper). No parameters.

```bash
curl "http://127.0.0.1:8080/api/v1/stats/active-jobs"
```

```json
{"active": 412, "delisted": 1290, "uncertain": 57, "unknown": 3, "staleAfterDays": 7}
```

| Field | Meaning |
|-------|---------|
| `active` | still listed: `lastSeen` within `listing_stale_after` of now (`active=true`) |
| `delisted` | safely delisted: not seen since, last seen well inside the scraped pages; or verified as delisted: `delistedAt` set by `verify-listings` (portal answered 404 or 410) and not seen after it (`active=false`) |
| `uncertain` | not seen since, but last seen near the end of the scraped pages or on an unknown page, and not verified (`active=uncertain`) |
| `unknown` | no `lastSeen` (stored before it existed, or never found again since `backfill-seen`) and not verified; matches no `active` value |
| `staleAfterDays` | `listing_stale_after` in days |

The four counts add up to all stored jobs.

### `GET /api/v1/stats/salary-bands`

Percentiles of the yearly gross salary of the jobs with a CHF salary range stated per
year or month: per job the midpoint `(salaryMin + salaryMax) / 2`. Left out: other
currencies (never converted), hourly and daily rates (often contractors; counted in
`salary-coverage`) and open ranges ("ab CHF 100'000", no midpoint). Overall and per
category (a job counts in each of its categories; most jobs first). MongoDB groups the
midpoints into 1000-CHF buckets; p25, median and p75 are interpolated between the closest
ranks and rounded to 100 CHF.

A group needs at least `minGroupSize` (5) jobs of at least `minCompanies` (3) different
companies (`companies`, by name, case-insensitive), also with filters: below that the
overall percentiles are `null` and a category is left out and counted in
`hiddenCategories`. Few jobs say little, and could point at a single employer.

| Parameter | Values | Default |
|-----------|--------|---------|
| `category` | a job category, case-insensitive; `byCategory` then holds only it | all |
| `experienceMin` | 0..50: jobs asking for at least this many years | 0 |
| `location` | 1 to 10 times, 1 to 100 characters: location contains any (case-insensitive, literal, as `location-count`) | all |

Invalid or repeated `category`/`experienceMin` return 400.

```bash
curl "http://127.0.0.1:8080/api/v1/stats/salary-bands?location=z%C3%BCrich&location=zurich&experienceMin=3"
```

```json
{"currency": "CHF", "period": "year", "minGroupSize": 5, "minCompanies": 3,
 "count": 212, "companies": 118, "p25": 105000, "median": 120000, "p75": 136500,
 "byCategory": [
   {"category": "SOFTWARE_DEVELOPER", "count": 97, "companies": 61, "p25": 108000, "median": 121500, "p75": 138000},
   {"category": "DEVOPS_ENGINEER", "count": 31, "companies": 24, "p25": 110000, "median": 125000, "p75": 140000}],
 "hiddenCategories": 6}
```

### `GET /api/v1/stats/salary-coverage`

How many jobs state a salary: overall, per category (most jobs first) and per month of
`postingDate` (oldest first; jobs without a posting date are left out of the months).
`withSalary` counts jobs with a structured salary (any currency), `withSalaryText` jobs
with a non-empty `salary` text, readable or not, `withHourlyOrDailyRate` the jobs of
`withSalary` stated per hour or day (not in the salary bands); `percentage` is
`withSalary / total`.

```json
{"total": 1200, "withSalary": 54, "percentage": 4.5, "withSalaryText": 310, "withHourlyOrDailyRate": 6,
 "byCategory": [{"category": "SOFTWARE_DEVELOPER", "total": 420, "withSalary": 21, "percentage": 5.0, "withSalaryText": 110, "withHourlyOrDailyRate": 3}],
 "byMonth": [{"month": "2026-11", "total": 380, "withSalary": 19, "percentage": 5.0, "withSalaryText": 95, "withHourlyOrDailyRate": 2}]}
```
