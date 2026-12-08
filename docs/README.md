# Documentation

Start with the [project README](../README.md) for an overview and the quickstart.

## Running the service

- [Configuration](configuration.md): configuration file, environment overrides, local
  override file, every key with its default, LLM behaviour and resource use.
- [Job alerts](alerts.md): saved searches, matching rules, ntfy and webhook channels,
  delivery, deduplication and `alerts test`.
- [Operations and security](operations.md): network exposure, API token, secrets, shutdown,
  upgrading and troubleshooting.
- [Maintenance commands](maintenance.md): `normalize`, `reprocess`, `backfill-seen`,
  `dedupe` and `verify-listings`, backups, load and locks.

## Data and API

- [Architecture](architecture.md): components, run lifecycle and data flow.
- [Stored job data](job-data.md): normalisation of LLM results, listing lifecycle
  (`firstSeen`, `lastSeen`, delisted) and structured salary.
- [API reference](api.md): route table, conventions, parameters and examples.
- [OpenAPI contract](openapi.yaml): machine-readable OpenAPI 3.1 specification.

## Observability and deployment

- [Metrics](metrics.md): Prometheus metrics and their labels.
- [Grafana](grafana.md): provisioned datasources and dashboards, adding panels, upgrades.
- [Kubernetes](kubernetes.md): manifests, step-by-step deployment, Ingress, upgrades.

## Contributing

- [Development](development.md): local setup, make targets, code layout and rules, adding a
  scraper, endpoint, alert criterion or metric.
- [Changelog](../CHANGELOG.md)
