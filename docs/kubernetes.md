# Kubernetes deployment

The manifests in `deployments/kubernetes/` run the app, a single MongoDB instance and
Prometheus in the namespace `job-scraper`. They were tested with Minikube, kind and
OrbStack; any cluster works once the image is available to it.

What the manifests contain:

| Object | Notes |
|--------|-------|
| Deployment `job-scraper` | 1 replica, image `job-scraper:latest` (`imagePullPolicy: IfNotPresent`), runs as uid 10001 with a read-only root filesystem, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, `/tmp` as `emptyDir`, 30 s termination grace period |
| Services `job-scraper-api` (8080), `job-scraper-metrics` (2112) | ClusterIP |
| StatefulSet `mongodb` | `mongo:7`, **1 replica** (no replica set), PVC `mongodb-data-mongodb-0`, uid 999, `mongosh` ping as probe |
| StatefulSet `prometheus` | `prom/prometheus:v2.54.1` |
| ConfigMap `app-config` (`configmap.yaml`) | Kubernetes-only env overrides, e.g. `PROCESSOR_TYPE=openai` (there is no Ollama in the cluster) |
| ConfigMaps `app-config-files`, `app-prompts` | **generated** from `configs/config.yaml` and `prompts/job_extraction.txt`; the name carries a content hash, so a changed config or prompt rolls the pod |
| `ingress.yaml` | optional, **not** part of the build (see [Ingress](#ingress-optional)) |
| `secrets.example.yaml` | template only; the Secrets are created by hand |

Grafana is not part of the Kubernetes setup; use docker compose for the dashboards.

## Steps

1. **Tools and cluster** (macOS example):

   ```bash
   brew install kubectl minikube
   minikube start
   ```

2. **Build the image and make it available to the cluster** (nothing is pulled from a
   registry):

   ```bash
   docker build -t job-scraper:latest .
   minikube image load job-scraper:latest          # Minikube
   kind load docker-image job-scraper:latest       # kind
   # OrbStack shares the Docker image store: nothing to do
   ```

   After a rebuild with the same tag, restart the pod
   (`kubectl rollout restart deployment/job-scraper -n job-scraper`) or use a new tag.
   For a real cluster, push the image to your registry and change `image:` in
   `deployment.yaml`.

3. **Create the namespace and the Secrets.** They are not part of the manifests and must
   never be committed. Replace every `CHANGE_ME`:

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
   same folder (git-ignored), fill it in and run
   `kubectl apply -n job-scraper -f deployments/kubernetes/secrets.yaml`.

   - `API_TOKEN` is **required**: the pod does not start without it.
   - Job alerts are optional: add `ALERTS_NTFY_TOPIC` (and `ALERTS_NTFY_TOKEN`) and/or
     `ALERTS_WEBHOOK_URL` (and `ALERTS_WEBHOOK_SECRET`) to `app-secrets`, e.g.
     `--from-literal=ALERTS_NTFY_TOPIC="jobs-$(openssl rand -hex 12)"`. Missing keys keep
     the channel off. The profiles live in the config (see below and
     [Job alerts](alerts.md)).
   - `CONNECTION_STRING` points at the Service `mongodb` of the single MongoDB pod
     (`mongodb-0.mongodb:27017` is equivalent). The root credentials authenticate against
     the `admin` database; URL-encode special characters in the password.

4. **Render and apply the manifests:**

   ```bash
   make -s k8s-manifests | kubectl apply -f -
   ```

   `make k8s-manifests` runs
   `kubectl kustomize --load-restrictor LoadRestrictionsNone deployments/kubernetes`.
   Plain `kubectl apply -k deployments/kubernetes/` fails on purpose: Kustomize reads the
   generated ConfigMaps' sources outside the folder only with that flag. Kubernetes-specific
   values belong as env variables into `configmap.yaml` or `deployment.yaml`; they override
   the keys of `configs/config.yaml` (see [Configuration](configuration.md)).

   **Alert profiles (optional).** `configs/config.local.yaml` is git-ignored and not part of
   the generated ConfigMap. To use your own profiles in the cluster, put them into a separate
   ConfigMap (e.g. `kubectl create configmap app-config-local -n job-scraper
   --from-file=config.local.yaml=configs/config.local.yaml`), mount it as a file (e.g. at
   `/app/config-local/config.local.yaml`) and set `JOBSCRAPER_CONFIG_LOCAL` to that path.
   Without it the shipped `config.yaml` applies, which has no profiles; nothing else is
   needed.

5. **Wait for the pods:**

   ```bash
   kubectl get pods -n job-scraper
   # job-scraper-...   1/1 Running
   # mongodb-0         1/1 Running
   # prometheus-0      1/1 Running
   ```

6. **Port-forward** (one terminal each):

   ```bash
   kubectl port-forward svc/job-scraper-api     -n job-scraper 8080:8080
   kubectl port-forward svc/job-scraper-metrics -n job-scraper 2112:2112
   kubectl port-forward svc/prometheus          -n job-scraper 9090:9090
   ```

7. **Verify and start a run:**

   ```bash
   curl http://localhost:8080/health                 # {"status":"healthy"}
   curl -i "http://localhost:8080/api/v1/jobs"       # [] and X-Total-Count: 0 at first

   API_TOKEN=$(kubectl get secret app-secrets -n job-scraper -o jsonpath='{.data.API_TOKEN}' | base64 -d)
   curl -X POST -H "Authorization: Bearer $API_TOKEN" \
     "http://localhost:8080/api/v1/scrape/jobsch?pages=1"
   # {"message":"Scraping job started","pages":"1","scraper":"jobsch"}

   curl http://localhost:8080/api/v1/scrapers/status
   kubectl logs -f deployment/job-scraper -n job-scraper
   ```

8. **Clean up** (deletes all data):

   ```bash
   kubectl delete namespace job-scraper
   minikube stop        # or: minikube delete
   ```

Optional: `minikube addons enable dashboard && minikube dashboard` and switch the
namespace to `job-scraper`.

## Ingress (optional)

`deployments/kubernetes/ingress.yaml` is left out of the build on purpose. `API_TOKEN`
protects only the state-changing (POST) endpoints; every GET endpoint (jobs, statistics) is
readable without a token, so an Ingress publishes all job data. For local use the
port-forwards are enough. To expose the API anyway, set the host in the file, enable an
ingress controller (`minikube addons enable ingress`), add TLS and apply the file separately:

```bash
kubectl apply -f deployments/kubernetes/ingress.yaml
```

## Upgrading from the earlier manifests

- **Apply command:** `kubectl apply -k` no longer works; use
  `make -s k8s-manifests | kubectl apply -f -`. The old hand-kept `config-files.yaml` and
  the demo `secrets.yaml` are gone; create the Secrets as in step 3.
- **`API_TOKEN`** is now a required key of `app-secrets`.
- **Images** are pinned: `mongo:7` (was `mongo:6.0`) and `prom/prometheus:v2.54.1`.
- **MongoDB from 3 replicas to 1.** The old StatefulSet started three independent MongoDB
  instances without `--replSet`, so the app may have written jobs to any of them. Scaling to
  1 keeps only `mongodb-0`; the PVCs `mongodb-data-mongodb-1` and `mongodb-data-mongodb-2`
  stay, but nothing mounts them any more. Export their data **before** applying the new
  manifests and merge it afterwards:

  ```bash
  for i in 1 2; do
    kubectl exec -n job-scraper mongodb-$i -- sh -c \
      'mongodump --quiet --archive --db jobsdb -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin' \
      > mongodb-$i.archive
  done
  # after the switch to 1 replica (duplicates of _id or url are reported and skipped;
  # repeat for mongodb-2.archive):
  kubectl exec -i -n job-scraper mongodb-0 -- sh -c \
    'mongorestore --archive -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin' \
    < mongodb-1.archive
  ```

  Delete the orphaned PVCs only after the merge
  (`kubectl delete pvc -n job-scraper mongodb-data-mongodb-1 mongodb-data-mongodb-2`).
  The archives contain job data; keep them out of the repository.
