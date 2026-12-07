# Grafana

docker compose starts Grafana 11.2 at <http://127.0.0.1:3001> (user `admin`, password from
`GRAFANA_ADMIN_PASSWORD`). Anonymous access is disabled. Nothing has to be set up by hand.

## What is provisioned

On start-up Grafana installs the
[Infinity](https://grafana.com/grafana/plugins/yesoreyeram-infinity-datasource/) plugin
(pinned in `GF_INSTALL_PLUGINS` in `docker-compose.yml`) and provisions from
`configs/grafana/provisioning`:

- **Job Scraper API** (`uid: job-scraper-api`): one Infinity datasource with the base URL
  `http://app:8080/api/v1`. Each panel query sets only the path (for example
  `/stats/top-skills` or `/stats/dev/cohort/architect/summary`), optional query parameters
  and the columns it reads. Queries use the backend parser, so they also work in Explore and
  alerting.
- **Prometheus** (`uid: prometheus`, default datasource) at `http://prometheus:9090` for the
  application metrics.
- The dashboards `configs/dashboards/job_scraper_dashboard.json` (overview) and
  `configs/dashboards/ch_dev_architect_dashboard.json` (Dev/Architect market). Changes to the
  files are picked up within 30 seconds.

Panels only show data once the app runs and at least one scrape run has saved jobs.

> **Plugin version:** Infinity 3.7.1 is the newest release that supports Grafana 11.2. Newer
> Infinity releases need Grafana 11.6 or later; bump both together.

## Adding a panel for an endpoint

Pick the datasource *Job Scraper API*, type *JSON*, parser *Backend*, set *URL* to the path
below `/api/v1` (see the [API reference](../README.md#api-reference)) and add one column per
JSON field. The backend parser returns columns sorted by name; tables that need another order
use an *Organize fields* transformation.

`/jobs` is paginated (default 50, at most 500 per request): job tables request
`?limit=500`. For counts per city use `/stats/location-count?q=...` instead of loading jobs.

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
