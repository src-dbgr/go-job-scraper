# Configuration

`configs/config.yaml` is the single place for defaults. **Every key can be overridden by an
environment variable** named after its path in upper case with dots replaced by underscores
(`ollama.model` → `OLLAMA_MODEL`, `scrapers.jobsch.query` → `SCRAPERS_JOBSCH_QUERY`). Empty
variables are ignored; `${VAR}` placeholders in the YAML are not expanded. **Durations need a
unit** (`500ms`, `20s`, `2h`); a bare number is rejected. Invalid values stop the app at
startup with a message naming the key.

## Local overrides

Personal settings, above all your alert profiles, do not belong in the
versioned `config.yaml`. Put them into `configs/config.local.yaml` (git-ignored, never copied
into the image; start from `cp configs/config.local.example.yaml configs/config.local.yaml`).
If it exists next to the `config.yaml` in use (`./configs` or `JOBSCRAPER_CONFIG_PATH`), it is
merged over `config.yaml` at startup and the log says `Merged local config override`:

- mappings are merged key by key, so set only the keys you change;
- lists, e.g. `alerts.profiles`, **replace** the list of `config.yaml` as a whole (they are
  not appended);
- environment variables still override both files;
- the secrets rule applies to it as well: `alerts.ntfy.token` or `alerts.webhook.secret` in
  it stop the app.

`JOBSCRAPER_CONFIG_LOCAL` names another file instead; that file must exist. Without a local
file nothing changes. docker compose mounts `./configs` read-only at `/app/configs`, so the
container reads the same file (restart the app after a change).

## Keys

| Key | Env variable | Default | Meaning |
|-----|--------------|---------|---------|
| `api.port` | `API_PORT` | `8080` | API port (1..65535) |
| `api.token` | `API_TOKEN` | empty | Bearer token for state-changing requests; empty = open (local use only). Never set it in the file. |
| `mongodb.uri` | `MONGODB_URI` | `mongodb://localhost:27018` | `mongodb://` or `mongodb+srv://` URI (compose: `mongodb://mongodb:27017`) |
| `mongodb.database` | `MONGODB_DATABASE` | `jobsdb` | Database name |
| `processor.type` | `PROCESSOR_TYPE` | `ollama` | `ollama` or `openai` |
| `processor.prompt_dir` | `PROCESSOR_PROMPT_DIR`, `JOBSCRAPER_PROMPT_PATH` | `prompts` | Directory with `job_extraction.txt`, relative to the working directory |
| `processor.structured_output` | `PROCESSOR_STRUCTURED_OUTPUT` | `true` | Send the result's JSON schema as `response_format` `json_schema` (strict); `false` = plain JSON mode (`json_object`) |
| `scrape_run_timeout` | `SCRAPE_RUN_TIMEOUT` | `2h` | **Required.** Deadline of every run; a hanging run is cancelled and frees its scraper |
| `scrape_failure_threshold` | `SCRAPE_FAILURE_THRESHOLD` | `0.2` | Share (0..1) of failed relevant jobs above which a run ends as `CompletedWithErrors` (or `Failed` if nothing was saved) |
| `scrape_failure_min_jobs` | `SCRAPE_FAILURE_MIN_JOBS` | `5` | Relevant jobs (>= 1) from which on the share is judged; below, any failure means `CompletedWithErrors` |
| `listing_stale_after` | `LISTING_STALE_AFTER` | `7d` | A job no scrape run has found for this long counts as no longer listed (`/jobs?active=`, `/stats/active-jobs`, `/stats/listing-duration`); whole days (`7d`) or a duration with unit (`36h`), at least `1h`. See [Listing lifecycle](job-data.md#listing-lifecycle-firstseen-lastseen) |
| `listing_safe_page_margin` | `LISTING_SAFE_PAGE_MARGIN` | `1` | A job not seen for `listing_stale_after` only counts as delisted if it was last seen on a page `<= default_pages − 1 − margin` of its scraper; otherwise it is "uncertain" (0..100) |
| `scrapers.<name>.base_url` | `SCRAPERS_JOBSCH_BASE_URL`, `SCRAPERS_JOBUP_BASE_URL` | `https://www.jobs.ch/api/v1`, `https://www.jobup.ch/api/v1` | JobCloud API base URL; a scraper without config section is disabled |
| `scrapers.<name>.api_key` | `SCRAPERS_<NAME>_API_KEY` | unset | Optional; the API needs none today |
| `scrapers.<name>.default_pages` | `SCRAPERS_<NAME>_DEFAULT_PAGES` | `5` | Pages per scheduled run and per API run without `pages` (<= `max_pages`) |
| `scrapers.<name>.max_pages` | `SCRAPERS_<NAME>_MAX_PAGES` | `20` | Upper limit for `pages` |
| `scrapers.<name>.page_size` | `SCRAPERS_<NAME>_PAGE_SIZE` | `20` | Search hits per page |
| `scrapers.<name>.query` | `SCRAPERS_<NAME>_QUERY` | `software` | Search term; empty = all listed jobs |
| `scrapers.<name>.schedule` | `SCRAPERS_<NAME>_SCHEDULE` | `0 */6 * * *` (jobsch), `30 */6 * * *` (jobup) | Five-field cron expression |
| `scrapers.<name>.request_delay` | `SCRAPERS_<NAME>_REQUEST_DELAY` | `500ms` | Minimum gap between requests of one portal; `0` or >= `10ms` |
| `scrapers.<name>.max_consecutive_failures` | `SCRAPERS_<NAME>_MAX_CONSECUTIVE_FAILURES` | `5` | Circuit breaker: abort the run after this many failed fetches in a row |
| `http_client.timeout` | `HTTP_CLIENT_TIMEOUT` | `20s` | Per attempt, >= `1s` |
| `http_client.user_agent` | `HTTP_CLIENT_USER_AGENT` | `job-scraper/{version} (+https://github.com/src-dbgr/go-job-scraper)` | `{version}` = build version; set your own contact URL in a fork, do not pose as a browser |
| `http_client.max_attempts` | `HTTP_CLIENT_MAX_ATTEMPTS` | `3` | 1..10 attempts for 429/502/503/504 and network errors (idempotent requests only) |
| `http_client.backoff_base` | `HTTP_CLIENT_BACKOFF_BASE` | `500ms` | First retry backoff (>= `10ms`), doubles per retry, with jitter |
| `http_client.max_retry_after` | `HTTP_CLIENT_MAX_RETRY_AFTER` | `30s` | Cap for a server's `Retry-After` (>= `1s`) |
| `logging.level` | `LOGGING_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `prometheus.port` | `PROMETHEUS_PORT` | `2112` | Metrics port; `0` = pick a free port |
| `ollama.api_url` | `OLLAMA_API_URL` | `http://host.docker.internal:11434/v1/chat/completions` | OpenAI-compatible endpoint of Ollama |
| `ollama.api_key` | `OLLAMA_API_KEY` | `ollama` | Sent as bearer token; a local Ollama ignores it (the `ollama` CLI reads this name for ollama.com, so do not export a real key under it in the server shell) |
| `ollama.model` | `OLLAMA_MODEL` | `qwen3.8:27b` | Model name as in `ollama list` |
| `ollama.timeout` | `OLLAMA_TIMEOUT` | `300s` | Per request (>= `1s`), without the wait for a free slot |
| `ollama.concurrency` | `OLLAMA_CONCURRENCY` | `1` | 1..64 requests in flight; raise only with `OLLAMA_NUM_PARALLEL` > 1 on the Ollama server |
| `ollama.keep_alive` | `JOBSCRAPER_OLLAMA_KEEP_ALIVE` | `30m` | `-1` = keep the model loaded, `0` = unload after each request, else a duration >= `1s`. `OLLAMA_KEEP_ALIVE` is deliberately not read. |
| `ollama.temperature` | `OLLAMA_TEMPERATURE` | `0` | Sampling temperature |
| `ollama.max_tokens` | `OLLAMA_MAX_TOKENS` | `2048` | Completion token limit |
| `ollama.top_p` | `OLLAMA_TOP_P` | `1` | Nucleus sampling |
| `openai.api_key` | `OPENAI_API_KEY` | empty | Required when `processor.type` is `openai` |
| `openai.api_url` | `OPENAI_API_URL` | `https://api.openai.com/v1/chat/completions` | Chat completions endpoint |
| `openai.model` | `OPENAI_MODEL` | `gpt-4o-mini` | Model name |
| `openai.timeout` | `OPENAI_TIMEOUT` | `300s` | Per request (>= `1s`), without the slot wait |
| `openai.concurrency` | `OPENAI_CONCURRENCY` | `4` | 1..64 requests in flight |
| `openai.temperature` | `OPENAI_TEMPERATURE` | `0` | Sampling temperature |
| `openai.max_tokens` | `OPENAI_MAX_TOKENS` | `4096` | Completion token limit |
| `openai.top_p` | `OPENAI_TOP_P` | `1` | Nucleus sampling |
| `openai.frequency_penalty` | `OPENAI_FREQUENCY_PENALTY` | `0` | Sent only if not 0 |
| `openai.presence_penalty` | `OPENAI_PRESENCE_PENALTY` | `0` | Sent only if not 0 |
| `alerts.profiles` | (file only) | `[]` | Saved searches; empty = no alerts. Keep your own in `config.local.yaml`. See [Job alerts](alerts.md) |
| `alerts.max_items` | `ALERTS_MAX_ITEMS` | `10` | Jobs listed per message (1..50); more are summed up as "and N more" |
| `alerts.timeout` | `ALERTS_TIMEOUT` | `5s` | Per HTTP attempt of a channel, >= `1s`; `timeout × max_attempts` must not exceed 30 s |
| `alerts.max_attempts` | `ALERTS_MAX_ATTEMPTS` | `3` | 1..10 attempts per message and channel; what is retried depends on the channel (see [Job alerts](alerts.md#delivery-and-failures)) |
| `alerts.ntfy.url` | `ALERTS_NTFY_URL` | `https://ntfy.sh` | ntfy server (ntfy.sh or self-hosted) |
| `alerts.ntfy.topic` | `ALERTS_NTFY_TOPIC` | empty | ntfy topic (1-64 of `A-Za-z0-9_-`); empty = ntfy off |
| — | `ALERTS_NTFY_TOKEN` | unset | ntfy access token, sent as `Authorization: Bearer`; **env only**, a key in the file is rejected |
| `alerts.webhook.url` | `ALERTS_WEBHOOK_URL` | empty | Generic webhook (JSON POST); empty = off |
| `alerts.webhook.secret_header` | `ALERTS_WEBHOOK_SECRET_HEADER` | `X-Job-Scraper-Secret` | Header that carries the webhook secret |
| — | `ALERTS_WEBHOOK_SECRET` | unset | Webhook secret; **env only**; unset = no header |

## Further environment variables

In the table above `<name>` is `jobsch` or `jobup`, `<NAME>` the same in upper case.
Further environment variables:

| Variable | Meaning |
|----------|---------|
| `JOBSCRAPER_CONFIG_PATH` | Extra directory searched for `config.yaml` before `./configs` (`/app/configs` in the image); `config.local.yaml` is looked for next to the `config.yaml` found |
| `JOBSCRAPER_CONFIG_LOCAL` | Explicit path of the local override file instead of `config.local.yaml` next to `config.yaml`; must exist |
| `JOBSCRAPER_IN_CONTAINER` | `true` skips loading `.env` |
| `GRAFANA_ADMIN_PASSWORD` | **Required by docker compose**; Grafana admin password for a new `grafana_data` volume |

## LLM behaviour

Requests ask for JSON output. With `processor.structured_output: true`
(default) they send the JSON schema of the result as `response_format:
{"type":"json_schema", ...}` in strict mode: every field of a job the LLM fills plus
`relevant` and the stated salary amounts (`salaryAmountMin`, `salaryAmountMax`), with enums
for `employmentType`, `workModel`, `salaryCurrency`, `salaryPeriod` and the categories named
in the prompt. OpenAI enforces the
schema; Ollama supports it according to the strings of the Ollama 0.40.21 binary (not yet
verified in a real run) and turns it into a grammar. If the endpoint rejects the schema with
a 400, the job is retried once with `json_object`, a warning is logged and `json_object` is
used for the rest of the process. Further: for Ollama the app also disables reasoning
(`think: false` and `reasoning_effort: "none"`; only the latter takes effect on Ollama's
OpenAI-compatible endpoint, tested with Ollama 0.40.21, older versions may keep reasoning).
The slot wait does not count against the request
`timeout` but does count against `scrape_run_timeout`; at startup the app logs a worst-case
estimate (`max_pages × page_size × timeout / concurrency`). A connection error, 5xx or 429 is
retried once (after 2 s or the 429's `Retry-After`, at most 30 s); a timeout is not retried.

## LLM resource use

The default 27B model loads into (V)RAM roughly at its download size
(`ollama list`) and keeps the GPU busy for about 30–45 s per posting; with
`keep_alive: 30m` it stays loaded between jobs. A run of 5 pages × 20 hits can take an hour
and noticeably slows the machine. On smaller hardware pick a smaller model
(`OLLAMA_MODEL=...` in `.env`), scrape fewer pages, run less often (`scrapers.*.schedule`),
or set `JOBSCRAPER_OLLAMA_KEEP_ALIVE=0` to free the memory after each request.

For normalisation of the LLM results and the stored fields see
[Stored job data](job-data.md).
