# Grafana

docker compose starts Grafana 13.3 at <http://127.0.0.1:3001> (user `admin`, password from
`GRAFANA_ADMIN_PASSWORD`). Anonymous access is disabled. Nothing has to be set up by hand.

## What is provisioned

On start-up Grafana installs the
[Infinity](https://grafana.com/grafana/plugins/yesoreyeram-infinity-datasource/) plugin
(pinned in `GF_PLUGINS_PREINSTALL_SYNC` in `docker-compose.yml`, installed before start-up) and provisions from
`configs/grafana/provisioning`:

- **Job Scraper API** (`uid: job-scraper-api`): one Infinity datasource with the base URL
  `http://app:8080/api/v1`. Each panel query sets only the path (for example
  `/stats/top-skills` or `/stats/dev/cohort/architect/summary`), optional query parameters
  and the columns it reads. Queries use the backend parser, so they also work in Explore and
  alerting.
- **Prometheus** (`uid: prometheus`, default datasource) at `http://prometheus:9090` for the
  application metrics.
- The dashboards `configs/dashboards/job_scraper_dashboard.json` (overview),
  `configs/dashboards/ch_dev_architect_dashboard.json` (Dev/Architect market) and
  `configs/dashboards/job_market_insights.json` (*Job Market Insights*, see below). Changes to
  the files are picked up within 30 seconds.

Panels only show data once the app runs and at least one scrape run has saved jobs.

> **Versions:** Grafana and Infinity are pinned together (Grafana 13.3.2, Infinity 4.1.8).
> Check the Grafana range of a new Infinity release on its plugin page before bumping one of
> them.

## Adding a panel for an endpoint

Pick the datasource *Job Scraper API*, type *JSON*, parser *Backend*, set *URL* to the path
below `/api/v1` (see the [API reference](api.md#routes)) and add one column per
JSON field. The backend parser returns columns sorted by name; tables that need another order
use an *Organize fields* transformation.

`/jobs` is paginated (default 50, at most 500 per request): job tables request
`?limit=500`. For counts per city use `/stats/location-count?q=...` instead of loading jobs;
the overview's *Postings by location* panel does this for the terms in its *Location*
variable (comma-separated, empty = no count).

## Job Market Insights

Dashboard `job-market-insights` (default range 90 days) shows the evaluations that otherwise
need curl. Every panel has a description (the *i* icon).

| Section | Endpoint or metric | Panels |
|---------|--------------------|--------|
| Salaries | `/stats/salary-bands` | P25, median, P75 (CHF per year), jobs, companies, hidden categories; bands per category as bar chart and table |
| Salary coverage | `/stats/salary-coverage` | share with structured salary, with salary text, hourly/daily rates, total; share per month; table per category |
| Market dynamics | `/stats/active-jobs`, `/stats/new-postings-per-day`, `/stats/listing-duration?window=90d` | jobs per listing state now (active, delisted, uncertain, without `lastSeen`); new postings per day; listing duration median, P75, P90 (days) overall and per category; counts of measured, uncertain, seen-once and left-censored jobs with an explanation |
| Operations | `jobscraper_scraper_job_results_total`, `jobscraper_scraper_run_duration_seconds`, `jobscraper_processor_operation_duration_seconds`, `jobscraper_processor_errors_total`, `jobscraper_processor_retries_total`, `jobscraper_alerts_matched_total`, `jobscraper_alerts_sent_total` | job results per outcome, runs and their duration, LLM request duration (p50/p90), LLM errors by type, alerts matched and sent |

The salary panels follow three variables; all start without a filter:

- **Category**: the categories present in the data (from `/stats/job-categories-counts`);
  *All* = no filter.
- **Min. years of experience**: `experienceMin`; `0` = no filter.
- **Location**: free text, several terms comma-separated (case-insensitive substring; give
  every spelling, for example with and without umlaut); empty = all locations.

The API rejects empty query parameters, so the variables carry the whole parameter: the
value of *Category* is `category=...` (*All* is `&`), and the hidden variable
`locationParams` turns *Location* into `location=...&location=...` (or `&`) with a JSONata
expression over inline data. The overview's hidden `locationCountUrl` works the same way;
without terms it points to `/scrapers/status`, which has no `count`, so the panel shows its
hint instead of an error.

Listing duration always covers the jobs last seen in the last 90 days and lags by
`listing_stale_after`; it does not follow the time picker. The listing-state counts
(`/stats/active-jobs`) cover all stored jobs at the moment of the query, also regardless of
the time picker; *Active jobs* matches the `X-Total-Count` of `/jobs?active=true`. Run
`job-scraper verify-listings` to turn uncertain jobs and jobs without `lastSeen` into
listed or delisted ones by asking the portal once per job (see [Listing
lifecycle](job-data.md#listing-lifecycle-firstseen-lastseen)).

The operations panels stay empty until a scrape run (and, for alerts, an alert profile)
produced the metrics. Prometheus keeps 15 days by default, and `increase()` does not count
the first run of a series after an app restart, so counts over long ranges are lower bounds.

## Editing the dashboard JSON

The dashboard files contain `\uXXXX` escapes. Edit them with exact text replacements (or in
the Grafana UI followed by *Export > Save to file*), never by re-serialising the whole file
with a JSON tool, which rewrites every escape and produces a huge diff.

## Admin password of an existing volume

Grafana applies `GRAFANA_ADMIN_PASSWORD` only when it initialises an empty `grafana_data`
volume. For an existing volume change the password once:

```bash
docker compose exec grafana grafana cli admin reset-admin-password '<new-password>'
```

## Upgrading Grafana

Grafana migrates its database in the `grafana_data` volume on the first start of a newer
version; an older version cannot open the migrated volume. Back up the volume first:

```bash
docker compose stop grafana
docker run --rm -v job-scraper_grafana_data:/from:ro -v job-scraper_grafana_data_backup:/to \
  alpine cp -a /from/. /to/
docker compose up -d grafana
```

(The volume name starts with the compose project name, by default the folder name; see
`docker volume ls`.) To go back, stop Grafana, copy the backup into `job-scraper_grafana_data`
the same way and start the previous image. On the jump from 11.2 to 13.3 the provisioned
dashboards, the datasources and dashboards saved in the volume stayed intact; the Infinity
plugin in the volume is updated on start-up.

## Upgrading from the JSON API plugin

Older setups used the deprecated JSON API plugin (`marcusolsson-json-datasource`) with one
datasource per endpoint (`v1 jobs`, `v1 top skills`, ...), created by provisioning or by the
removed script `scripts/manage_grafana_v1_datasources.sh`. After pulling:

1. `docker compose up -d grafana` installs Infinity. The datasource provisioning lists every
   old `v1 ...` datasource under `deleteDatasources`, so Grafana deletes them on start-up
   (also those the script created, as they have the same names).
2. The provisioned dashboards are replaced from `configs/dashboards` within 30 seconds.
   Copies you imported or saved under another UID still point to the deleted datasources;
   delete them or re-import the files from `configs/dashboards`.
3. The old plugin stays in the volume until you remove it:

   ```bash
   docker compose exec grafana grafana cli plugins remove marcusolsson-json-datasource
   docker compose restart grafana
   ```

## Troubleshooting

- **Panels show "no data":** check that the API answers inside the compose network
  (*Connections > Data sources > Job Scraper API > Save & test*) and that MongoDB holds jobs
  (`curl -i http://127.0.0.1:8080/api/v1/jobs?limit=1` shows `X-Total-Count`).
- **Datasource errors after an upgrade:** see [Upgrading](#upgrading-from-the-json-api-plugin);
  dashboards saved under another UID still reference the removed `v1 ...` datasources.
- **Login fails with the new password:** the volume predates it; reset it as shown above.
