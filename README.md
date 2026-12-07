# Job Scraper - Go Application

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8.svg)](https://golang.org/doc/devel/release.html)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

A scalable job scraping application written in Go that collects, processes, and analyzes job postings from various sources. The application leverages OpenAI's ChatGPT API by default (while maintaining extensibility for other LLM services with API support) for intelligent data extraction and provides comprehensive monitoring and analytics through Prometheus and Grafana.

<details>
<summary><strong>Table of Contents</strong></summary>

- [Job Scraper - Go Application](#job-scraper---go-application)
  - [Features](#features)
    - [Core Features](#core-features)
  - [Architecture](#architecture)
  - [Initial Setup and Configuration](#initial-setup-and-configuration)
    - [Prerequisites](#prerequisites)
    - [Environment Setup](#environment-setup)
    - [Deployment and Local Execution Options](#deployment-and-local-execution-options)
      - [Local Development](#local-development)
      - [Starting / Running Locally](#starting--running-locally)
      - [Docker Deployment](#docker-deployment)
      - [Kubernetes Deployment (Minikube and MacOS)](#kubernetes-deployment-minikube-and-macos)
      - [Service Access](#service-access)
    - [Verification](#verification)
  - [Usage](#usage)
    - [API Endpoints](#api-endpoints)
      - [Scraping Operations](#scraping-operations)
      - [Data Access](#data-access)
  - [Monitoring \& Observability](#monitoring--observability)
    - [Prometheus Metrics](#prometheus-metrics)
      - [API Metrics](#api-metrics)
      - [Scraper Metrics](#scraper-metrics)
      - [Processor Metrics](#processor-metrics)
      - [Storage Metrics](#storage-metrics)
    - [Prometheus Configuration](#prometheus-configuration)
    - [Grafana Setup and Usage](#grafana-setup-and-usage)
      - [Initial Access](#initial-access)
      - [Datasources and Dashboards (provisioned)](#datasources-and-dashboards-provisioned)
      - [Upgrading an Existing grafana_data Volume](#upgrading-an-existing-grafana_data-volume)
      - [Additional Data Sources (Optional)](#additional-data-sources-optional)
      - [Grafana Dashboard Maintenance](#grafana-dashboard-maintenance)
    - [Troubleshooting](#troubleshooting)
  - [Extending the Application](#extending-the-application)
    - [Adding a New Scraper](#adding-a-new-scraper)
    - [Adding New Metrics](#adding-new-metrics)
    - [Adding New API Endpoints](#adding-new-api-endpoints)
  - [Testing](#testing)
    - [Running Tests](#running-tests)
    - [Code Style Guidelines](#code-style-guidelines)
    - [Security Considerations](#security-considerations)
  - [License](#license)
</details>

## Features

### Core Features
- Modular scraper architecture extensible for multiple job portals
- Intelligent job data extraction using ChatGPT
- MongoDB persistence layer
- RESTful API for data access and control
- Comprehensive metrics and monitoring
- Kubernetes-ready deployment
- Scheduled scraping with configurable intervals

## Architecture

```mermaid
%%{init: {'theme': 'base', 'themeVariables': { 'lineColor': '#000' }}}%%
graph TD
    subgraph Architecture ["System Architecture"]
        subgraph External [" "]
            A[REST API]
            CR[⏰ Cron Scheduler]
        end
        
        subgraph Core ["Core Application"]
            A --> B[Scraper Service]
            CR --> B
            B --> C[Job Processors]
            C --> D[Storage Layer]
            B --> E[Metrics Collector]
            C --> F[LLM Processor Interface]
            D --> G[(MongoDB)]
            E --> H[Prometheus]
            
            subgraph LLM ["LLM Services"]
                F --> I[OpenAI Service]
                F --> J[...]
                F --> K[Other LLM API Services, i.e. Anthropic, Gemini etc.]
            end
        end

        GF([📊 Grafana Dashboard]) -.-> H
        GF -.-> G
    end
    
    style A fill:#fff,stroke:#000,color:#000
    style CR fill:#fff,stroke:#000,color:#000
    style B fill:#fff,stroke:#000,color:#000
    style C fill:#fff,stroke:#000,color:#000
    style D fill:#fff,stroke:#000,color:#000
    style E fill:#fff,stroke:#000,color:#000
    style F fill:#fff,stroke:#000,color:#000
    style G fill:#fff,stroke:#000,color:#000
    style H fill:#fff,stroke:#000,color:#000
    style I fill:#fff,stroke:#000,color:#000
    style GF fill:#fff,stroke:#000,color:#000

    style J fill:#f0f0f0,stroke:#000,color:#000
    style K fill:#f0f0f0,stroke:#000,color:#000

    classDef subgraphStyle fill:transparent,stroke-dasharray: 5 5,stroke:#000,color:#000;
    class LLM subgraphStyle;

    classDef coreStyle fill:#fafafa,stroke-dasharray: 2 2, stroke:#000,color:#000;
    class Core,External coreStyle;

    classDef architectureStyle fill:#fff,stroke:#000,color:#000;
    class Architecture architectureStyle;
```

The application follows a modular, layered architecture:
- **API Layer**: HTTP endpoints for control and data access
- **Service Layer**: Business logic and orchestration
- **Processor Layer**: Data processing and enrichment
- **Storage Layer**: Data persistence and retrieval
- **Metrics Layer**: Performance and operational metrics

## Initial Setup and Configuration

### Prerequisites
- Go 1.27+
- Docker and Docker Compose
- MongoDB 6.0+
- OpenAI API key
- Kubernetes (If you want a production deployment, or Minikube for local testing in K8s)

### Environment Setup

1. Clone the repository:
```bash
git clone https://github.com/src-dbgr/go-job-scraper.git
cd go-job-scraper
```

2. Configure environment variables:
```bash
# Create an environment file
touch .env
```

3. Set required environment variables in `.env`:

Variables Explanation:
- MONGODB_URI: MongoDB connection string
- MONGODB_DATABASE: Database name
- OPENAI_API_KEY: Your OpenAI API key
- SCRAPERS_JOBSCH_BASE_URL: Base URL for the jobs.ch API (default in `config.yaml`)
- GRAFANA_ADMIN_PASSWORD: Password for the Grafana admin user. **Required** for
  `docker compose` (it refuses to start without it); there is no `admin` default anymore.

Defaults live in `configs/config.yaml`. Any key there can be overridden by an environment
variable named after its path in upper case with dots replaced by underscores
(`ollama.model` -> `OLLAMA_MODEL`, `scrapers.jobsch.query` -> `SCRAPERS_JOBSCH_QUERY`).
Empty variables are ignored; `${VAR}` placeholders in the YAML are not expanded.

Example
```bash
# Core Settings
MONGODB_URI=mongodb://mongodb:27017
MONGODB_DATABASE=jobsdb
OPENAI_API_KEY=<your-openai-api-key>
OPENAI_API_URL=https://api.openai.com/v1/chat/completions

# Monitoring Settings (required by docker compose; pick your own)
GRAFANA_ADMIN_PASSWORD=<a-strong-password>
```

4. Configure application settings if required in `config.yaml`:

> **Breaking change:** `scrape_run_timeout` is now a required key. A custom
> `config.yaml` without it fails at startup with
> `required configuration field missing: scrape_run_timeout`. Add it (the shipped
> default is `2h`) or set `SCRAPE_RUN_TIMEOUT`. The value needs a unit (`90m`, `2h`);
> a bare number is rejected.

```yaml
api:
  port: 8080  # Default port, overwritten by env var
  token: ""   # optional bearer token for POST endpoints; set API_TOKEN instead

mongodb:
  uri: mongodb://localhost:27018  # override with MONGODB_URI
  database: jobsdb                # override with MONGODB_DATABASE

scrape_run_timeout: 2h  # required; deadline of every scrape run (SCRAPE_RUN_TIMEOUT)
# Share of failed jobs (0..1) above which a run ends as CompletedWithErrors, or Failed if
# it saved nothing (SCRAPE_FAILURE_THRESHOLD; default 0.2)
scrape_failure_threshold: 0.2
# Relevant jobs needed before the share is judged, >= 1 (SCRAPE_FAILURE_MIN_JOBS; default 5)
scrape_failure_min_jobs: 5

scrapers:
  jobsch:
    base_url: https://www.jobs.ch/api/v1
    default_pages: 5         # Default # of pages for the scheduler
    max_pages: 20            # Max pages per scrape run
    page_size: 20            # Search hits per page
    query: software          # Search term; empty = all listed jobs
    schedule: "0 */6 * * *"  # Cron expression for every 6 hours

logging:
  level: "info"

prometheus:
  port: 2112

openai:
  api_key: ""  # set OPENAI_API_KEY
  api_url: https://api.openai.com/v1/chat/completions
  model: gpt-4o-mini
  timeout: 300s     # per request, unit required, >= 1s (OPENAI_TIMEOUT)
  concurrency: 4    # 1..64 LLM requests in flight (OPENAI_CONCURRENCY)
  temperature: 1
  max_tokens: 500
  top_p: 1
  frequency_penalty: 0
  presence_penalty: 0

ollama:
  api_url: http://host.docker.internal:11434/v1/chat/completions
  model: qwen3.8:27b
  timeout: 300s     # per request, unit required, >= 1s (OLLAMA_TIMEOUT)
  concurrency: 1    # 1..64 LLM requests in flight (OLLAMA_CONCURRENCY)
  keep_alive: 30m   # -1 = for good, 0 = unload at once (JOBSCRAPER_OLLAMA_KEEP_ALIVE)
```

**LLM throughput.** Scraping and parsing run in parallel, but at most `concurrency` LLM
requests of a provider are in flight at once; further jobs wait for a free slot.
- The slots are shared by all scrapers: a jobs.ch and a jobup.ch run at the same time
  take turns.
- `timeout` starts only when a request is sent, so the wait for a slot never counts
  against it. The slot wait does count against `scrape_run_timeout`: jobs still waiting
  when a run hits it are cancelled. At startup the app warns if a run at `max_pages`
  could exceed it in the worst case (`max_pages * page_size * timeout / concurrency`).
- A request that fails to connect or gets a 5xx or 429 is retried once, after 2s or
  the 429's `Retry-After` (at most 30s). A timeout is not retried: at temperature 0 the
  same request would most likely run as long again. A cancelled run stops at once.
- Ollama serves one request per model unless the server runs with
  `OLLAMA_NUM_PARALLEL` > 1, so raise `ollama.concurrency` only together with that.
- A bare number for `timeout` is rejected, as is a `concurrency` outside 1..64.
- `ollama.keep_alive` is sent with every request (Ollama semantics: `-1` = keep loaded,
  `0` = unload at once, or a duration such as `30m`). Its environment override is
  `JOBSCRAPER_OLLAMA_KEEP_ALIVE`, not `OLLAMA_KEEP_ALIVE`, which belongs to the Ollama
  server. The other `OLLAMA_*` variables of the app (`OLLAMA_API_URL`, `OLLAMA_MODEL`,
  `OLLAMA_API_KEY`, `OLLAMA_TIMEOUT`, `OLLAMA_CONCURRENCY`, ...) are not read by the
  Ollama server; `OLLAMA_API_KEY` is also read by the `ollama` CLI for ollama.com, so do
  not export a real key under that name in the server's shell.
- Ollama ignores `think: false` on its OpenAI-compatible endpoint; the app also sends
  `reasoning_effort: "none"`, which turns reasoning off there (tested with Ollama
  0.40.21; older versions may not support it and then keep reasoning).

### Deployment and Local Execution Options

#### Local Development
1. Install dependencies:
```bash
make deps
```

2. Start required services:
```bash
docker compose up -d mongodb prometheus grafana
```

3. Build and run the application:
```bash
make build
./dist/job-scraper # runs the application
```

#### Starting / Running Locally
1. cd into `go-job-scraper`
2. Start the application by executing `go run ./cmd/scraper/main.go`
3. Trigger the scrape process: `curl -X POST "http://localhost:8080/api/v1/scrape/jobsch?pages=2"`
   1. Adjust the number of considered pages to your needs. Notice, you need to have a ChatGPT API Key in place.
   2. One page on jobsch contains 20 Jobs, so 2 pages as set here will contain 40 jobs that will be processed by ChatGPT

#### Docker Deployment
Start the complete application stack:
```bash
docker compose up -d
```

This includes:
- Job Scraper application
- MongoDB database
- Prometheus monitoring
- Grafana dashboards

**Network exposure.** All published ports are bound to `127.0.0.1` only (API 8080, metrics
2112, MongoDB 27018, Prometheus 9090, Grafana 3001). MongoDB runs without authentication and
the API is open unless `API_TOKEN` is set, so neither should be reachable from the network.
Mongo auth is not enabled on purpose: switching an existing `mongodb_data` volume to auth
needs a manual user migration. If you need remote access, use an SSH tunnel or a reverse
proxy with authentication instead of changing the bindings to `0.0.0.0`.

> **Breaking change:** `GRAFANA_ADMIN_PASSWORD` must be set (in `.env` or the shell),
> otherwise `docker compose` aborts with `set GRAFANA_ADMIN_PASSWORD`. Grafana applies the
> value only when it initialises an empty `grafana_data` volume; for an existing volume
> change the password once with
> `docker compose exec grafana grafana cli admin reset-admin-password '<new-password>'`.
> Anonymous access is disabled (`GF_AUTH_ANONYMOUS_ENABLED=false`).

Prometheus scrapes the `app` service inside the compose network (`app:2112`, see
`prometheus.yml`). If you run the scraper on the host instead, see the comment there.

#### Kubernetes Deployment (Minikube and MacOS)

1. **Install `kubectl`**:

   ```bash
   brew install kubectl
   ```

2. **Install Minikube**:

   ```bash
   brew install minikube
   ```

3. **Start Minikube**:

   ```bash
   minikube start
   ```

4. **Navigate to the project directory**:

   ```bash
   cd <your-path>/go-job-scraper
   ```

5. **Build the Docker image**:

   ```bash
   docker build -t job-scraper:latest .
   ```

6. **Load the Docker image into the cluster** (the Deployment uses
   `imagePullPolicy: IfNotPresent`, so the locally loaded `job-scraper:latest` is used and
   nothing is pulled from a registry):

   ```bash
   minikube image load job-scraper:latest          # Minikube
   kind load docker-image job-scraper:latest       # kind
   # OrbStack Kubernetes shares the Docker image store: the image from step 5 is already there
   ```

   After a rebuild with the same tag, restart the pod (`kubectl rollout restart
   deployment/job-scraper -n job-scraper`) or use a new tag.

7. **Create the namespace and the Secrets**:

   The Secrets are not part of the manifests and are never committed. Create them once
   (replace every `CHANGE_ME`):

   ```bash
   kubectl create namespace job-scraper

   kubectl create secret generic app-secrets -n job-scraper \
     --from-literal=OPENAI_API_KEY=CHANGE_ME \
     --from-literal=API_TOKEN="$(openssl rand -hex 32)"

   kubectl create secret generic mongodb-secrets -n job-scraper \
     --from-literal=root-username=CHANGE_ME \
     --from-literal=root-password=CHANGE_ME \
     --from-literal=CONNECTION_STRING='mongodb://CHANGE_ME:CHANGE_ME@mongodb:27017'
   ```

   Alternatively copy `deployments/kubernetes/secrets.example.yaml` to `secrets.yaml` in the
   same folder (ignored by Git), fill it in and run
   `kubectl apply -n job-scraper -f deployments/kubernetes/secrets.yaml`.
   The pod does not start without `API_TOKEN`.
   `CONNECTION_STRING` points at the Service `mongodb` of the single MongoDB pod
   (`mongodb-0.mongodb:27017` is equivalent); the root credentials authenticate against the
   `admin` database. URL-encode special characters in the password.

8. **Apply the Kubernetes configurations**:

   ```bash
   make -s k8s-manifests | kubectl apply -f -
   ```

   `make k8s-manifests` runs
   `kubectl kustomize --load-restrictor LoadRestrictionsNone deployments/kubernetes`.
   The ConfigMaps `app-config-files` and `app-prompts` are generated directly from
   `configs/config.yaml` and `prompts/job_extraction.txt`, so there is no second copy to keep
   in sync; their names get a content hash, so a changed config or prompt rolls the pod.
   Plain `kubectl apply -k deployments/kubernetes/` fails on purpose, because Kustomize only
   reads files outside the kustomization folder with that flag.
   Kubernetes-specific values (MongoDB URI from the Secret, prompt and config paths,
   `PROCESSOR_TYPE=openai`) are set as environment variables in
   `deployments/kubernetes/configmap.yaml` and `deployment.yaml`; they override the keys of
   `configs/config.yaml`.

   MongoDB runs as a single instance (StatefulSet `mongodb` with 1 replica, no replica set,
   data on the PVC `mongodb-data-mongodb-0`, non-root uid 999, `mongosh` ping as probe). The
   app creates its indexes at startup, so no init script is needed.

   **Upgrading from the earlier 3-replica manifest**: the old StatefulSet started three
   independent MongoDB instances without `--replSet`, so the app may have written jobs to
   any of them. Scaling to 1 keeps only `mongodb-0`; the PVCs `mongodb-data-mongodb-1` and
   `mongodb-data-mongodb-2` stay, but nothing mounts them any more. Before applying, check
   and export the data of the other pods, e.g.:

   ```bash
   for i in 1 2; do
     kubectl exec -n job-scraper mongodb-$i -- sh -c \
       'mongodump --quiet --archive --db jobsdb -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin' \
       > mongodb-$i.archive
   done
   # after the switch to 1 replica, merge into mongodb-0 (duplicates of _id or url are
   # reported and skipped; repeat for mongodb-2.archive):
   kubectl exec -i -n job-scraper mongodb-0 -- sh -c \
     'mongorestore --archive -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin' \
     < mongodb-1.archive
   ```

   Delete the orphaned PVCs only after the merge
   (`kubectl delete pvc -n job-scraper mongodb-data-mongodb-1 mongodb-data-mongodb-2`).
   The archives contain job data; keep them out of the repository.

   **Ingress (optional)**: `deployments/kubernetes/ingress.yaml` is not part of the build on
   purpose. `API_TOKEN` protects only the POST endpoints; every GET endpoint (jobs,
   statistics) is readable without a token, so an Ingress publishes all job data. For local
   use the port-forwards in step 10 are enough. To expose the API anyway, set the host in
   the file, enable an ingress controller (`minikube addons enable ingress`), add TLS and
   apply it separately with `kubectl apply -f deployments/kubernetes/ingress.yaml`.

9. **Check Pod status** (repeat until all pods are in the "Running" state):

   ```bash
   kubectl get pods -n job-scraper
   ```

   Expected output:

   ```bash
   NAME                           READY   STATUS    RESTARTS   AGE
   job-scraper-59db9bd6cb-wtr2m   1/1     Running   0          43s
   mongodb-0                      1/1     Running   0          43s
   prometheus-0                   1/1     Running   0          43s
   ```

10. **Port-forward services**:

    - **Prometheus** (in a new terminal, keep this terminal open):

      ```bash
      kubectl port-forward svc/prometheus -n job-scraper 9090:9090
      ```

    - **Job Scraper API** (in a new terminal, keep this terminal open):

      ```bash
      kubectl port-forward svc/job-scraper-api -n job-scraper 8080:8080
      ```

    - **Prometheus Metrics** (in a new terminal, keep this terminal open):

      ```bash
      kubectl port-forward svc/job-scraper-metrics -n job-scraper 2112:2112
      ```

11. **Verify the application is running**:

    - **Check application health**:

      ```bash
      curl http://localhost:8080/health
      ```

      Expected result:

      ```bash
      {"status":"healthy"}
      ```

    - **Check jobs in the database** (should be empty initially):

      ```bash
      curl http://localhost:8080/api/v1/jobs
      ```

      Expected result:

      ```bash
      null
      ```

12. **Start a scraping job**:

    ```bash
    API_TOKEN=$(kubectl get secret app-secrets -n job-scraper -o jsonpath='{.data.API_TOKEN}' | base64 -d)
    curl -X POST -H "Authorization: Bearer $API_TOKEN" \
      "http://localhost:8080/api/v1/scrape/jobsch?pages=1"
    ```

    Expected result:

    ```bash
    {"message":"Scraping job started","pages":"1","scraper":"jobsch"}
    ```

13. **Inspect application logs**:

    ```bash
    kubectl logs -f deployment/job-scraper -n job-scraper
    ```

    Expected output:

    ```bash
    # Something like this
    {"level":"warn","error":"open .env: no such file or directory","time":"2024-11-25T16:10:30Z","message":"Error loading .env file"}
    {"level":"info","time":"2024-11-25T16:10:30Z","message":"Application initialized, starting..."}
    {"level":"info","time":"2024-11-25T16:10:30Z","message":"Application started successfully"}
    {"level":"info","time":"2024-11-25T16:10:30Z","message":"Starting application..."}
    {"level":"info","address":":8080","time":"2024-11-25T16:10:30Z","message":"Starting API server"}
    {"level":"info","port":2112,"time":"2024-11-25T16:10:30Z","message":"Starting Prometheus metrics server"}
    {"level":"info","time":"2024-11-25T16:10:30Z","message":"Starting Prometheus metrics server on :2112"}
    {"level":"info","scraper":"jobsch","pages":1,"time":"2024-11-25T16:21:36Z","message":"Starting scraper"}
    {"level":"info","page":1,"pageSize":20,"url":"https://www.jobs.ch/api/v1/public/search?page=1&query=software&rows=20","time":"2024-11-25T16:21:36Z","message":"Scraping jobs.ch page"}
    {"level":"info","job_title":"System Engineer Junior/Senior","extracted_skills":[],"time":"2024-11-25T16:21:42Z","message":"Processed job with OpenAI"}
    {"level":"info","job_url":"https://www.jobs.ch/api/v1/public/search/job/3b711e5a-f0e6-40b8-a8c8-df1c5bea1458","job_title":"System Engineer Junior/Senior","time":"2024-11-25T16:21:42Z","message":"Successfully processed and saved job"}
    {"level":"info","job_title":"Applikations-SupporterIn","extracted_skills":[],"time":"2024-11-25T16:21:51Z","message":"Processed job with OpenAI"}
    {"level":"info","job_url":"https://www.jobs.ch/api/v1/public/search/job/9fa18efa-f0b1-4632-ac72-4c9fc7773551","job_title":"Applikations-SupporterIn","time":"2024-11-25T16:21:51Z","message":"Successfully processed and saved job"}
    ...
    ```

14. **Inspect Prometheus metrics**:

    ```bash
    curl http://localhost:2112/metrics
    ```

    Expected output:

    ```bash
    # HELP go_gc_duration_seconds A summary of the wall-time pause (stop-the-world) duration in garbage collection cycles.
    # TYPE go_gc_duration_seconds summary
    go_gc_duration_seconds{quantile="0"} 4.6666e-05
    go_gc_duration_seconds{quantile="0.25"} 9.4958e-05
    ...
    jobscraper_http_request_duration_seconds_bucket{handler="/api/v1/scrape/{scraper}",method="POST",status="202",le="1"} 1
    ...
    jobscraper_storage_operation_duration_seconds_bucket{operation="save_job",status="success",le="10"} 20
    ...
    promhttp_metric_handler_requests_total{code="200"} 61
    promhttp_metric_handler_requests_total{code="500"} 0
    promhttp_metric_handler_requests_total{code="503"} 0
    # HELP total_jobs Total number of jobs
    # TYPE total_jobs gauge
    total_jobs 20
    ```

15. **Open the Prometheus GUI**:

    ```bash
    open http://localhost:9090
    ```

    The Prometheus GUI should open in your browser.

16. **K8s Dasboard (optional)**:
    In order to enable a K8s dasboard you can proceed with the following steps:
    ```bash
    # activates the dashboard
    minikube addons enable dashboard
    ```
    
    ```bash
    # starts the dashboard
    minikube dashboard
    ```
    - Switch the namespace in the dropdown at the top of the page from `default` to `job-scraper`
    
    <details>
    <summary>K8s Dashboard (click to expand)</summary>

    ![K8s Dashboard](misc/screenshots/job-scraper-k8s-dashboard.png)
    </details>
    
    [Local Kubernetes Dashboard](http://127.0.0.1:50052/api/v1/namespaces/kubernetes-dashboard/services/http:kubernetes-dashboard:/proxy/#/workloads?namespace=job-scraper)

17.  **Stop Minikube**
    
      ```bash
      minikube stop
      ```

18.  **Delete the setup if required (WARNING: This will delete all data)**:

      **Delete the namespace**:

      ```bash
      kubectl delete namespace job-scraper
      ```

      **Delete Minikube cluster**:

      ```bash
      minikube delete
      ```

**Note**: Before deploying, make sure to:
- Replace the registry with your actual container registry
- Only if you apply the optional Ingress: update its host and add TLS (see step 8)
- Create the Secrets `app-secrets` and `mongodb-secrets` (step 7); never commit them
- Adjust resource limits based on your needs

#### Service Access
After successful deployment, access services at:
- Job Scraper API: http://localhost:8080
- Prometheus: http://localhost:9090
- Grafana: http://localhost:3000 (docker compose: http://127.0.0.1:3001)
- MongoDB: localhost:27017 (docker compose: 127.0.0.1:27018)

### Verification
Verify the setup with:
```bash
# Check service health
curl http://localhost:8080/health

# Verify metrics endpoint
curl http://localhost:2112/metrics

# Test API access
curl http://localhost:8080/api/v1/scrapers/status
```

## Usage

### API Endpoints

#### Scraping Operations

> **Changed behaviour of `POST /api/v1/scrape/{scraper}`:**
> - Without `pages`, a run now scrapes the scraper's `default_pages` (before: 1 page).
> - An invalid `pages` (not a number, < 1 or > `max_pages`) is now rejected with 400
>   (before: silently replaced by 1, and values above `max_pages` were accepted).
> - A second start while the same scraper runs (scheduled or API-triggered) gets 409.
> - With `api.token` / `API_TOKEN` set, the request needs the bearer token.

```bash
# Start a scraping job (pages: 1..max_pages of the scraper, default default_pages).
# 202 = started, 409 = this scraper is already running, 400 = invalid pages,
# 404 = unknown scraper, 503 = shutting down (see Retry-After).
# Every run is cancelled after scrape_run_timeout (default 2h).
curl -X POST "http://localhost:8080/api/v1/scrape/jobsch?pages=2"

# With api.token / API_TOKEN set, every POST needs the bearer token (else 401):
curl -X POST -H "Authorization: Bearer $API_TOKEN" http://localhost:8080/api/v1/scrape/jobsch

# Last run per scraper (scheduled or API-triggered): Running, Completed,
# CompletedWithErrors, Failed or Cancelled, with start/end time, job counts and an error
# category (storage error, scrape failed, partial failure, all jobs failed, cancelled,
# cancelled: shutdown, timeout); details are only logged.
curl http://localhost:8080/api/v1/scrapers/status
```

The job counts grow while a run is going on:

```json
[{"name": "jobsch", "status": "CompletedWithErrors", "pages": 1,
  "jobs": 4, "total_jobs": 20, "saved": 4, "skipped_known": 9, "skipped_non_it": 2,
  "failed": 5, "started_at": "2026-12-07T18:00:00Z",
  "finished_at": "2026-12-07T18:09:12Z", "error": "partial failure"}]
```

| Field | Meaning |
|-------|---------|
| `total_jobs` | jobs found: search hits with a job ID (before: only the jobs fetched, and only set at the end) |
| `saved` | processed and saved; `jobs` holds the same value and stays for compatibility |
| `skipped_known` | already in the database, not fetched or processed again |
| `skipped_non_it` | the LLM answered `{"relevant": false}` (clearly non-IT posting, apprenticeship, internship); logged at info, no error |
| `failed` | lost to a failed detail fetch, an LLM or storage error (including an LLM result without a title), or a panic; a job dropped by a cancellation does not count |

`total_jobs` = `saved` + `skipped_known` + `skipped_non_it` + `failed` once a run has
completed. The relevant jobs are `total_jobs - skipped_known - skipped_non_it`. From
`scrape_failure_min_jobs` (default 5) relevant jobs on, a run whose share
`failed / relevant` exceeds `scrape_failure_threshold` (default 0.2) ends as
`CompletedWithErrors` with error `partial failure`, or as `Failed` with
`all jobs failed` if it saved no job. With fewer relevant jobs (e.g. 40 hits, 39 already
stored, 1 failed) any failed job means `CompletedWithErrors`, never `Failed`. A run that
was aborted, cancelled, timed out or panicked keeps its state and category. Every run
ends with the info log line `Scrape run finished` carrying all counts; the scheduler and
the API log `CompletedWithErrors` as a warning and only `Failed` as an error.

```bash
# Get specific job by ID (24-character hex ObjectID; anything else: 400, unknown ID: 404)
curl http://localhost:8080/api/v1/jobs/{id}
```

> **Responses:** every error is JSON `{"error": "<message>", "code": "<CODE>"}` with
> `Content-Type: application/json` (before: plain text). Codes: `VALIDATION_ERROR` (400),
> `UNAUTHORIZED` (401), `NOT_FOUND` (404), `CONFLICT` (409), `SERVICE_UNAVAILABLE` (503),
> `INTERNAL_ERROR` (500). An empty result is `[]` (before: `null`). An invalid job ID and
> an invalid `sizeType` in `/stats/companies-by-size/{sizeType}` now return 400 (before: 500).

#### Data Access
```bash
# List jobs, one page at a time (newest postingDate first). The body is a JSON array
# without the description field (GET /api/v1/jobs/{id} returns the full document);
# the header X-Total-Count holds the number of all jobs.
#   limit   1..500, default 50
#   skip    (or offset) >= 0, default 0
#   sort    -postingDate (default) or postingDate
# Invalid or repeated parameters return 400.
curl -i "http://localhost:8080/api/v1/jobs?limit=100&skip=200"

# Get job statistics
curl http://localhost:8080/api/v1/stats/job-categories-counts

# Count jobs whose location contains any q (case-insensitive, literal; 1..10 terms)
curl "http://localhost:8080/api/v1/stats/location-count?q=zurich&q=z%C3%BCrich"
# -> {"count":123}

# Skill movers: whitelist skill shares of Dev jobs, late vs early window.
#   months  1..36, default 6: the last N months up to today (UTC) vs the N months before
#   or all of fromA, toA, fromB, toB (YYYY-MM-DD, "to" exclusive) instead of months
# lowConfidence is true if either window has fewer than 80 Dev jobs. If a window has no
# Dev job at all, direction is "unknown" and deltaPp (and that window's share) is null.
curl "http://localhost:8080/api/v1/stats/dev/skill-movers?months=12"
```

> **Unknown values in statistics:** `companySize` and `yearsOfExperience` are 0 when a
> posting does not state them. The stats endpoints treat 0 (and a missing value) as
> unknown and leave it out of size/experience buckets and averages. In
> `/stats/company-size-distribution` such jobs form the category `Unknown` (before: `Small`);
> `/stats/companies-by-size` reports `companySize: null` for a company without any known
> size; the cohort summary reports `avgExperienceYears: null` without any known value.
> `/stats/avg-salary-by-education` averages only salaries that are a plain number.

## Monitoring & Observability

### Prometheus Metrics

The application exposes metrics at `:2112/metrics`. Here are the key metric categories:

#### API Metrics
```go
HTTPRequestDuration // Duration of HTTP requests
HTTPRequestsTotal   // Total number of HTTP requests
ActiveRequests      // Number of currently active requests
```

#### Scraper Metrics
```go
ScrapingDuration    // jobscraper_scraper_operation_duration_seconds{scraper,status}: one fetch (search page with its detail requests)
ScraperRunDuration  // jobscraper_scraper_run_duration_seconds{scraper,status}: whole run incl. LLM and saving; status completed|completed_with_errors|failed|cancelled
ScrapedJobsTotal    // jobscraper_scraper_jobs_total{scraper,status}: jobs returned by fetch operations
ScraperJobResults   // jobscraper_scraper_job_results_total{scraper,result}: every job a run found, by outcome saved|skipped_known|skipped_non_it|failed; scraper is the config key (jobsch) as in run_duration_seconds
ScraperErrors       // jobscraper_scraper_errors_total{scraper,error_type}
```

#### Processor (LLM) Metrics
Label `processor` is the provider (`ollama`, `openai`).
```go
ProcessorDuration     // jobscraper_processor_operation_duration_seconds{processor,status}: one LLM request, without the slot wait
ProcessorErrors       // jobscraper_processor_errors_total{processor,error_type}: timeout, connection, http_5xx, http_429,
                      //   http_4xx, http_status (other non-2xx), decode, empty, parse, no_title (LLM result without a title; the job counts as failed). Jobs the LLM skips with {"relevant": false} are no error: see job_results_total{result="skipped_non_it"}
ProcessorRetries      // jobscraper_processor_retries_total{processor}
ProcessorTokens       // jobscraper_processor_tokens_total{processor,model,type}: type prompt|completion, from the response usage
ProcessorSlotWait     // jobscraper_processor_slot_wait_seconds{processor}: wait for a free request slot (processor concurrency)
ProcessorSlotsWaiting // jobscraper_processor_slot_waiting{processor}: jobs waiting for a slot
ProcessorInFlight     // jobscraper_processor_requests_in_flight{processor}
```
Requests cancelled with their run are not counted. Per request the app logs `LLM request
finished` at debug level (duration, slot wait, tokens); per run it logs `Scrape run LLM
summary` at info level (requests, total and mean LLM time, slot wait, tokens).

#### Storage Metrics
```go
DBOperationDuration // Duration of database operations
DBOperationsTotal   // Total number of database operations
DBConnectionsActive // Number of active database connections
```

### Prometheus Configuration

The application uses the following Prometheus config (prometheus.yml) for the K8s deployment:
1. Access Prometheus GUI at http://localhost:9090
2. Retrieve the Prometheus metrics

    ```bash
    curl http://localhost:2112/metrics
    ```

### Grafana Setup and Usage

#### Initial Access
1. Access Grafana at http://127.0.0.1:3001 (docker compose; http://localhost:3000 elsewhere)
2. Login with default credentials:
   - Username: `admin`
   - Password: Value from `GRAFANA_ADMIN_PASSWORD` in your `.env` (required, no default)

#### Datasources and Dashboards (provisioned)

With docker compose nothing has to be set up by hand. On start-up Grafana installs the
[Infinity](https://grafana.com/grafana/plugins/yesoreyeram-infinity-datasource/) plugin
(pinned in `GF_INSTALL_PLUGINS` in `docker-compose.yml`) and provisions from
`configs/grafana/provisioning`:

- **Job Scraper API** (`uid: job-scraper-api`): one Infinity datasource with the base URL
  `http://app:8080/api/v1`. Each panel query sets only the path (for example
  `/stats/top-skills` or `/stats/dev/cohort/architect/summary`), optional query parameters and
  the columns it reads (backend parser, so queries also work in Explore and alerting).
- **Prometheus** (`uid: prometheus`, default datasource) for the application metrics.
- The dashboards `configs/dashboards/job_scraper_dashboard.json` and
  `configs/dashboards/ch_dev_architect_dashboard.json`.

To add a panel for another endpoint, pick the datasource *Job Scraper API*, type *JSON*,
parser *Backend*, set *URL* to the path below `/api/v1` and add one column per JSON field.
The backend parser returns columns sorted by name; tables that need a different order use an
*Organize fields* transformation.

> Plugin version: Infinity 3.7.1 is the newest release that supports Grafana 11.2. Newer
> Infinity releases need Grafana 11.6 or later; bump both together.

#### Upgrading an Existing grafana_data Volume

Older setups used the deprecated JSON API plugin (`marcusolsson-json-datasource`) with one
datasource per endpoint (`v1 jobs`, `v1 top skills`, ...), created by provisioning or by the
removed script `scripts/manage_grafana_v1_datasources.sh`. After pulling this change:

1. `docker compose up -d grafana` installs Infinity. The datasource provisioning lists every
   old `v1 ...` datasource under `deleteDatasources`, so Grafana deletes them on start-up
   (also the ones the script created, as they have the same names).
2. The provisioned dashboards are replaced from `configs/dashboards` within 30 seconds. Copies
   you imported or saved under another UID still point to the deleted datasources; delete them
   or re-import the files from `configs/dashboards`.
3. The old plugin stays installed in the volume until you remove it:
   ```bash
   docker compose exec grafana grafana cli plugins remove marcusolsson-json-datasource
   docker compose restart grafana
   ```

#### Additional Data Sources (Optional)

Prometheus is provisioned as well (`http://prometheus:9090`) and can be used for system
metrics like scraping performance and API response times alongside the job market analytics.

> Note: Your scraping application must be running as it exposes the necessary REST endpoints. Also you need scraped data to be available in your MongoDB in order to visualize anything in grafana

#### Grafana Dashboard Maintenance

Check the dashboard's health:
1. Verify all panels are loading data correctly
2. Check API endpoint connectivity (*Connections > Data sources > Job Scraper API > Save & test*)
3. Review any error messages in panel queries
4. Update time ranges for relevant insights

### Troubleshooting

Common issues and solutions:

1. Metrics not showing up:
   - Check if the application is exposing metrics on port 2112 for Prometheus or 8080 for API access, example: 
      ```bash
      curl http://localhost:8080/api/v1/stats/job-categories-counts
      ```
   - Verify Prometheus target is reachable
   - Check for any firewall issues

2. Grafana connection issues:
   - Verify Prometheus data source configuration (according Prometheus datasource needs to be configured) and the Datasource connection URL needs to be: `http://host.docker.internal:<port>` in case you run it locally in Docker
   - Check network connectivity between containers
   - Validate authentication settings
   - MongoDB must be up and running and should contain Documents (scraped job data) in database `jobsdb` that hold the collection `jobs`
     - You can utilize a tool such as `MongoDB Compass` to inspect the database
     
     - Checking MongoDB connection with mongosh:
      ```bash
      # Using mongosh
      mongosh "mongodb://localhost:27017/jobsdb"

      # Check collections
      show collections

      # Check job data
      db.jobs.findOne()
      ```

3. Missing data points:
   - Check scrape interval configuration
   - Verify metric collection is active
   - Check for any rate limiting issues

## Extending the Application

### Adding a New Scraper

1. Create a new scraper package:
```go
// internal/scraper/newportal/newportal_scraper.go

package newportal

type NewPortalScraper struct {
    client     HTTPClient
    baseURL    string
    jobFetcher JobFetcher
}

func NewNewPortalScraper(config Config) *NewPortalScraper {
    return &NewPortalScraper{
        client:  &http.Client{},
        baseURL: config.BaseURL,
    }
}

func (s *NewPortalScraper) Scrape(ctx context.Context) ([]models.Job, error) {
    // Implement scraping logic
}
```

2. Register the scraper in `initScrapers` (`internal/app/scraper.go`):
```go
// internal/app/scraper.go

func initScrapers(cfg *config.Config) map[string]scraper.Scraper {
    // ...
    if sc := cfg.Scrapers["newportal"]; sc != nil {
        scrapers["newportal"] = newportal.NewNewPortalScraper(newportal.Config{BaseURL: sc.BaseURL})
    }
    // ...
}
```

3. Add configuration:
```yaml
scrapers:
  newportal:
    base_url: https://api.newportal.com
    schedule: "0 */6 * * *"
```

### Adding New Metrics

1. Define metrics in a domain file:
```go
// internal/metrics/domains/newmetrics.go

var (
    NewMetric = promauto.NewCounter(
        prometheus.CounterOpts{
            Name: "jobscraper_new_metric_total",
            Help: "Description of the metric",
        },
    )
)
```

2. Implement collection logic in relevant components.

### Adding New API Endpoints

1. Create handler function:
```go
// internal/api/new_handler.go

func (a *API) handleNewEndpoint(w http.ResponseWriter, r *http.Request) {
    // Implement handler logic
}
```

2. Register route:
```go
// internal/api/api.go

func (a *API) setupRoutes() {
    v1Router.HandleFunc("/new/endpoint", a.handleNewEndpoint).Methods("GET")
}
```

## Testing

### Running Tests

```bash
# Run all tests
make test

# Run unit tests only
make test-unit

# Run integration tests
make test-integration

# Generate coverage report
make cover
```

### Code Style Guidelines

- Follow Go best practices and idioms
- Use meaningful variable and function names
- Write tests for new functionality
- Update documentation as needed
- Add appropriate logging and metrics

### Security Considerations
- All API keys and sensitive data should be stored securely
- The application doesn't implement authentication by default
- For production deployments, consider adding:
  - API authentication
  - HTTPS/TLS
  - Network policies in Kubernetes
  - Rate limiting

## License

This project is licensed under the GPL v3 License - see the [LICENSE](LICENSE) file for details.
