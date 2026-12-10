# Maintenance commands

normalize, reprocess, backfill-seen, dedupe and verify-listings rework stored jobs.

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

| Command | Purpose |
|---------|---------|
| [`normalize`](#normalize) | Apply the current normalization rules to stored jobs (no LLM) |
| [`reprocess`](#reprocess) | Run stored source data through the configured LLM again |
| [`backfill-seen`](#backfill-seen) | Fill `firstSeen` and `source` of jobs stored before they existed |
| [`dedupe`](#dedupe) | Remove duplicate jobs with the same `url` and restore the unique index |
| [`verify-listings`](#verify-listings) | Ask the portal whether uncertain or unknown jobs are still listed |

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

## normalize

```text
job-scraper normalize [--dry-run] [--limit N]
```

Applies the current normalization rules to every stored job and writes back only what changes in `mustSkills`, `optionalSkills`, `languages`, `benefits`, `jobCategories`, `employmentType` (`workModel`/`remote` are not guessed). A job without a structured salary gets `salaryMin`/`salaryMax`, currency and period from its `salary` text if the parser can read it (`salarySource: parsed`); a stored structured salary is never overwritten. Needs no source data, so it also cleans up old jobs; idempotent. A job changed by someone else meanwhile is skipped ("changed concurrently"). `--dry-run` counts the changes and shows examples. Needs no LLM and no lock.

Skills of the skill taxonomy get their canonical spelling (`java`, `JAVA` -> `Java`), so
after a run old jobs no longer hold case variants of them; skills outside the taxonomy
(e.g. `Project management` vs `Project Management`) keep their spelling. The skill
statistics count skills case-insensitively anyway, with or without this cleanup (see
[api.md](api.md#statistics)).

## reprocess

```text
job-scraper reprocess [--dry-run | --preview] [--allow-empty] [--limit N] [--since DATE] [--scraper NAME]
```

Runs the stored source data through the configured LLM again and writes the fields the processor derives (title, description, company, location, dates, skills, categories, languages, benefits, salary and the structured salary fields, experience, education, company size, work culture, work model, remote, employment type, `isActive`, `sourceTitle`) where they changed. `_id`, `url`, `link`, `source`, `firstSeen`, `lastSeen` and any other field stay. An empty result (empty text, 0, empty list, no date) does not replace a stored value, `isActive` is only written if the source data states `is_active` and `remote` only with a work model, unless `--allow-empty`. `--limit` takes the newest source data first, `--since` (`YYYY-MM-DD` UTC or RFC 3339) filters on `fetchedAt`, `--scraper` on the scraper key (`jobsch`, `jobup`). Jobs the LLM now marks as not relevant and failed jobs stay unchanged. The structured salary fields are one group: a new structured salary replaces all five, a changed `salary` text without one removes them, otherwise they stay; a salary from the portal data (`source`) stays, and the group is not written if `salarySource` changed meanwhile (e.g. by `normalize`). `--dry-run` only counts the selected jobs (no LLM); `--preview` calls the LLM for 5 jobs (or `--limit`) and prints the changes per job without writing.

## backfill-seen

```text
job-scraper backfill-seen [--dry-run] [--limit N]
```

Fills `firstSeen` and `source` of jobs stored before they existed, from what the job already holds: `firstSeen` = creation time of its ObjectID (the scrape that stored it; `postingDate` if the ID holds no time), `source` = the scraper whose `base_url` the job URL starts with (the report counts jobs that match none). `lastSeen` stays empty: when an old job was last listed is unknown, so it is neither listed nor delisted until a scrape run finds it again. Only empty fields are filled; a value written meanwhile is kept ("changed concurrently"). Idempotent; no LLM, no portal request, no lock. Run it once after the update.

## dedupe

```text
job-scraper dedupe [--dry-run]
```

Removes duplicate jobs: data from before the unique index `uniq_url` may hold several jobs with the same `url`, which keeps that index from being created (startup warning "Could not ensure MongoDB indexes (existing duplicate URLs may block unique index; run job-scraper dedupe)"), lets statistics count a job more than once and leaves `SaveJob` without its duplicate check. Per URL it keeps the job with the newest `_id` (the most recent processing; among copies stored in the same second the ObjectID order decides, deterministically) and its content fields as they are, and merges only the lifecycle fields of all copies into it: `firstSeen` = the earliest, `lastSeen` = the latest together with the `lastSeenPage` of the copy that has it, `source` if the kept job has none; unset values never replace set ones. Then it deletes the other copies and creates the missing job indexes; the report says whether `uniq_url` exists now (no restart needed), and the command exits with 1 if it still does not. Jobs without `url` are counted but never touched (more than one of them also blocks the index). Every write is conditional on the lifecycle fields (`firstSeen`, `lastSeen`, `lastSeenPage`, `source`): the kept job is updated by its `_id` only if they are still as read, and each copy is deleted by its `_id` and `url` only if its own are still as read; the content fields of the copies are not checked, they are discarded by design. A URL whose jobs changed in those fields in between is skipped or left partly merged ("changed concurrently"), never loses a lifecycle value, and is finished by the next run. All duplicates are read in one aggregation (without `uniq_url` there is no index on `url`); if another job index cannot be created, the command reports it and exits with 1 too. Idempotent; no LLM, no portal request. Holds the maintenance lock like `reprocess` (refuses to start while a scrape runs). `--dry-run` takes no lock, writes nothing and reports the duplicated URLs, the jobs it would delete, the most copies per URL and 5 example URLs.

## verify-listings

```text
job-scraper verify-listings [--dry-run] [--limit N] [--only all|uncertain|unknown] [--delay D]
```

Asks the portal once for the detail URL (`url`) of each candidate and records the answer, so `/stats/active-jobs` and `/jobs?active=` no longer depend on the search pages alone. Candidates: the `uncertain` jobs and the jobs without `lastSeen` (`--only` picks one group) of a configured scraper (`jobsch`, `jobup`; the request goes to its `base_url`, other URLs are skipped) that are not verified as delisted (no `delistedAt`, or seen again after it), newest stored first (`_id` descending), at most `--limit`. **200** with the job's detail JSON (its `job_id` or `id` equals the ID in the URL): `lastSeen` = now and `lastSeenPage` removed (no search page saw it), an outdated `delistedAt` removed; any other 200 (e.g. a block page) counts as failed. **404** with the portal's "Could not find job" error: `delistedAt` = now (a 404 without it counts as failed, so a changed API path cannot delist jobs). **410**: `delistedAt` = end of the `publication_end_date` day in Europe/Zurich (the next midnight there, in UTC; now if missing, unreadable or in the future; `lastSeen` if before it). Anything else (other status, redirect, network error) counts as failed and writes nothing. Requests go one after another, at least `--delay` apart (default `1s`; the scraper's `request_delay` if larger), with the `http_client` settings but without retrying 429; the run stops at the first **429** or after 5 failed checks or writes in a row. It exits with 1 after a stop and also after any single failed check or write (the others are recorded). Every write is conditional on `delistedAt` and `lastSeen` being unchanged since the read ("changed concurrently" otherwise). No LLM. It takes **no maintenance lock** and runs alongside scrape runs (a full run can take hours and would block every scheduled scrape with 409): a scrape only moves `lastSeen` forward and removes `delistedAt` when its sighting is not older than it, so a sighting between read and write makes the write miss, and one written later either predates the check (the portal's answer stays) or lists the job again. `--dry-run` sends no request and only counts the candidates per group. Start with `--limit` (e.g. 100) to check the answers, then run it after a few scrape runs, e.g. weekly; 1000 candidates take about 17 minutes. Report: `verify-listings: N candidates, X checked, A still listed, D delisted (404: a, 410: b), F failed, C changed concurrently`.

## Load and locks

`reprocess` loads the local LLM as hard as a large scrape: with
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
