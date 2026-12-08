# Job alerts

Job seekers learn about new matching postings right away instead of searching dashboards.
Saved searches ("profiles") live in the config under `alerts.profiles`, on purpose not behind
an API endpoint, so that no new writable surface is exposed. Put your own profiles into the
git-ignored `configs/config.local.yaml` (see [Local overrides](configuration.md#local-overrides)), not into the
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

## Matching

Matching uses the normalised fields only (no LLM call). An omitted key does not filter;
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

## Channels

Every profile goes to every configured channel.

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

## Delivery and failures

Each channel has its own HTTP client (`alerts.timeout` per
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

## Deduplication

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

## Trying out a profile

`job-scraper alerts test --profile NAME [--dry-run] [--days N]`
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

## Adding a profile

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
needed). For Kubernetes see [Kubernetes](kubernetes.md). docker compose passes
the `ALERTS_NTFY_*` and `ALERTS_WEBHOOK_*` variables from `.env` to the app. There is no API
endpoint for alerts.
