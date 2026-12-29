# Observability and Logging

Streamline emits structured logs, distributed traces and metrics. All three go over OTLP to a single endpoint; logs additionally go to stderr or a file.

- [Application logs](#application-logs)
- [HTTP access logs](#http-access-logs)
- [Automatic log context](#automatic-log-context)
- [OpenTelemetry](#opentelemetry)
- [A ready-made stack](#a-ready-made-stack)
- [What to alert on](#what-to-alert-on)

---

## Application logs

```yaml
log:
  app:
    enabled: true
    level: info        # debug | info | warn | error
    format: text       # text | json
    output: stderr     # stderr, an absolute path, or a path relative to data_dir
    rotate:
      max_size_mb: 100
      max_backups: 5
      max_age_days: 30
      compress: true
```

`text` is human-readable and right for `docker logs` or a terminal. `json` is right for anything that ships logs onward.

`rotate` only applies when `output` is a file path; rotating stderr is meaningless.

`level` and `format` govern this output only. With an OTel endpoint set, the [log pipeline](#logs) carries every level, `debug` included.

Beyond the four standard levels there's one more: **`CRITICAL`** (rendered as such, ranked above `error`). It's reserved for panics, invariant violations and unrecoverable conditions.

> [!TIP]
> A `CRITICAL` line is never routine — it's the one to page on.

---

## HTTP access logs

A separate logger with its own switch, so you can keep application logs at `debug` without drowning in request lines, or vice versa.

```yaml
log:
  http:
    enabled: true
    format: json       # json | combined
    output: stderr
    rotate: { ... }
```

`combined` approximates the Apache combined format with one deliberate deviation: **timestamps are RFC3339**, not Apache's `02/Jan/2006:15:04:05 -0700`. Log parsers expecting strict Apache format need adjusting.

The access logger sits outside panic recovery and authentication, so it records refused requests, 404s and panics too. A request that authenticated as a user carries `user.id` and `user.email`. `/health`, `/static/*` and `/api/docs` are left out. With an OTel endpoint set, the same lines also go to the [log pipeline](#logs).

---

## Automatic log context

Every log line made with a request context is enriched automatically. You don't configure this and you can't turn it off:

| Field | Source |
| --- | --- |
| `request_id` | chi's request ID middleware |
| `user.id`, `user.email`, `user.roles` | Auth claims of the caller, following OTel semantic conventions v1.40.0. A line about another account (an admin editing or unlocking one) names it `target.user.*` |
| `http.route` | The chi route *pattern* — `/api/v1/movies/{id}`, not `/api/v1/movies/42` |
| `trace_id`, `span_id` | The active OTel span. On records exported over OTLP and on access log lines, when an endpoint is set; application lines on stderr or in a file carry `request_id` instead |

`http.route` carrying the pattern rather than the concrete path is what makes aggregation useful — you can group by route without high-cardinality explosion.

`trace_id` on every exported record is the important one: it links a log entry to the trace that produced it, so you can pivot from "this request errored" to the full span tree in one click.

---

## OpenTelemetry

```yaml
otel:
  endpoint: "alloy.observability.svc.cluster.local:4318"
  insecure: true
  sample_ratio: 0.05
  environment: "prod"
```

An empty endpoint disables OTel export entirely — no traces, no metrics, no log bridge. That's the default.

Traces, metrics and logs are all batch-exported to that single endpoint.

> [!IMPORTANT]
> The SDK defaults to HTTPS. For a plaintext collector set `otel.insecure: true` (the environment variable `OTEL_EXPORTER_OTLP_INSECURE=true` does the same). Forgetting this is the usual reason a correctly-configured endpoint receives nothing.

`otel.sample_ratio` is the head sampling rate for root spans, `0`–`1`, defaulting to `0.05`. The DB driver is instrumented, so `1.0` exports every SQL statement. Setting `OTEL_TRACES_SAMPLER` overrides it — Streamline stands aside and lets the SDK read the standard variables.

`otel.environment` fills `deployment.environment.name` on the resource. Two installs exporting to one collector are otherwise indistinguishable; the resource also carries host and OS attributes, and honours `OTEL_RESOURCE_ATTRIBUTES`.

> [!NOTE]
> `log.app.enabled: false` disables the **stderr sink only**. Traces, metrics and OTLP-exported logs continue as long as `otel.endpoint` is set. (Before 3.1.0 it disabled the whole pipeline — see [Upgrading](Upgrading#310).)

If the collector is unreachable, the export failure is logged to stderr as `opentelemetry export failed`, at most once a minute. Silence there means export is working — or that `log.app.enabled` is false.

### Traces

Every package has its own tracer, named `github.com/datahearth/streamline/internal/<pkg>`. Spans are named `<pkg>.<op>`:

```
download.grab
rss.process_movie
indexer.query
metadata.tmdb.search_movie
importer.run
```

Service methods add domain attributes to their spans, so a trace tells you *which* movie, *which* indexer, *which* client — not just that a grab happened.

Outbound HTTP is instrumented via a shared `otelhttp`-wrapped client, so calls to TMDB, TVDB, your indexers, your download clients and your media servers all appear as child spans with their own timings. When something is slow, the trace shows you whether it's Streamline or the thing it's talking to.

### Metrics

The database layer is auto-instrumented — SQL queries are traced via `otelsql`, and the statistics of its two connection pools (`db.client.connection.pool.name` is `write` or `read`) are registered as metrics. Go runtime metrics (goroutine count, memory used and allocated, GC heap goal) are exported too.

Beyond those, the series worth building alerts on:

| Metric | What it answers |
| --- | --- |
| `streamline.scheduler.job.last_success_unixtime` | "Has this background job stopped running?" A job that silently dies produces no errors to count — only a timestamp that stops advancing. Only jobs on an interval report it; a [job that runs once](Scheduled-Jobs#jobs-that-run-once) does not. |
| `streamline.download.client_reachable` | Whether each download client answered its last call. `0` for more than a few minutes means the client is down. |
| `streamline.bittorrent.stalled_torrents` | Incomplete torrents with no peers, not counting one that is checking its data. |
| `streamline.bittorrent.pending_data_removals` | Removed torrents whose files could not be deleted yet. Retried every minute; a value that stays up is a permission or storage problem. |
| `streamline.library.pending_file_removals` · `streamline.download.pending_torrent_removals` | Files and torrents of titles deleted with their files that are not gone yet. Retried every minute; a value that stays up is a permission problem, an offline library folder or a download client that is down. The log names each file and the reason. |
| `streamline.transcoding.running` vs `.max_concurrent` | Saturated or stalled. Queue depth is `streamline_transcode_jobs_by_status{status="queued"}`. |
| `streamline.importer.outcomes` | Imports by `held` / `failed` / `terminal` / `succeeded`; `streamline.importer.queued` is the backlog. |
| `streamline.indexer.queries` / `.feeds` | Per-indexer outcome, split into `unauthorized`, `timeout`, `unreachable`, `bad_response`, `bad_request`, `unexpected_status`, `misconfigured` and, for built-in indexers, `login_failed` and `challenge` — an expired API key and a dead tracker are different problems. `bad_request` is a tracker refusing the search itself (Jackett does this for an id its tracker cannot search by); Streamline then asks again with a wider search, and a retry that fails is counted as `retry_<outcome>`. |
| `streamline.mediaserver.refreshes` | Per-server refresh outcome; catches Plex failing while Jellyfin works. `scope` says whether the server rescanned the changed folders or its whole library — a steady `library` usually means a missing path mapping. |
| `streamline.download.stalled` | Stalled downloads acted on, by `outcome`: `replaced`, `replaced_by_hand`, `refused`, `no_other_release`, `moved_on` (it came back to life, or its title did, before anything changed), `failed`. |
| `streamline.auth.api_rejections` | Rejected `/api/v1` authentication by method and reason. |
| `streamline.auth.ratelimit.table_full` | **Any non-zero rate means the login rate limiter has stopped limiting.** |
| `streamline_requests_by_status{status="pending"}` | Request backlog. `streamline_movies_by_status` covers the wanted count, `streamline_episodes_by_status` wanted and downloading. |
| `streamline.metadata.hardcover.requests` | Hardcover calls by `outcome` — a climbing rate-limited count means the day's budget is going to scans or refreshes. |
| `streamline.music.hydrations` / `streamline.books.hydrations` | Background filling-in of albums and series volumes by outcome; a stuck artist page shows up here as failures. |
| `streamline.music.tag_writes` | Music tag writes by outcome — failures are usually file ownership, see [Tags and artwork](Music-and-Books#tags-and-artwork). |
| `streamline.music.cover_resolutions` | Which source each album cover came from (`source`). |
| `streamline.mailer.sends` | [Send to Kindle](Send-to-Kindle) emails by outcome — the only signal a background series send failed, besides its `WARN` line. |
| `streamline.mcp.tool_calls` | What [assistants](MCP) call, by `tool` and `outcome` (`success`, `refused`, `error`). |
| `streamline.oauth.tokens` | Tokens given to connected apps, by `grant_type` and `outcome`. |
| `streamline.extension.requests` | Requests served by each extension (`extension`) and their `outcome`. |

### Logs

The `otelslog` bridge sends application logs down the OTLP logs pipeline in addition to stderr/file. So with an endpoint configured, logs reach your collector already correlated to traces by ID, without a log shipper parsing text.

---

## A ready-made stack

The repository ships a working observability stack so you don't have to assemble one to try this.

**Docker Compose:**

```bash
docker compose -f deploy/compose.observability.yaml up -d
```

```mermaid
flowchart LR
  S[Streamline] -->|OTLP| A[Grafana Alloy]
  A --> VM[VictoriaMetrics]
  A --> VL[VictoriaLogs]
  A --> VT[VictoriaTraces]
  VM --> G[Grafana]
  VL --> G
  VT --> G
```

Point `otel.endpoint` at Alloy on `4318` and set `otel.insecure: true`.

**Kubernetes:** the Helm chart has an optional `observability` subchart wiring the same components from their upstream charts:

```yaml
observability:
  enabled: true
```

It installs into the `observability` namespace, auto-sets `otel.endpoint` to the in-cluster Alloy service with `otel.insecure: true`, and provisions the Streamline dashboard into its Grafana. Two gotchas are already handled in the chart, but worth knowing if you're adapting it:

- **Cross-namespace DNS needs an FQDN.** `alloy:4318` won't resolve from the `streamline` namespace; `alloy.observability.svc.cluster.local:4318` will.
- **The VictoriaMetrics/Logs/Traces charts** at v0.35 / 0.12 / 0.0.7 have a selector/label mismatch — the selector uses `app: server` but templates drop it. The workaround is `server.podLabels.app: server` in each subchart's values, which the observability subchart sets.

### Using your own Grafana and collector

Already running Grafana and a collector? Leave the subchart off and have the chart ship only the dashboard and the OTLP wiring:

```yaml
config:
  otel:
    endpoint: http://alloy.monitoring.svc.cluster.local:4318
grafanaDashboard:
  enabled: true
  labels:
    grafana_dashboard: "1"        # your sidecar's label / labelValue
  annotations:
    grafana_folder: Media         # your sidecar's folderAnnotation, if any
  logs:
    type: loki                    # or victorialogs
```

- **The endpoint is OTLP over HTTP**, usually port `4318`. Not gRPC. The chart accepts `host:port` or a URL. With `http://`, the chart also sets `otel.insecure: true`. With `https://`, it sets it to `false`. A URL with a path is refused: the app posts to `/v1/traces`, `/v1/metrics` and `/v1/logs` under `host:port` and can't take a prefix.
- **The dashboard reads Prometheus-style names**: `streamline_movies_total`, `http_server_request_duration_seconds_bucket` with `http_route` and `http_response_status_code` labels. You get these when the collector converts OTLP through the Prometheus translator, for example Alloy's `otelcol.exporter.prometheus` into `prometheus.remote_write`, as the subchart does. VictoriaMetrics' own OTLP endpoint needs `-opentelemetry.usePrometheusNaming` to produce the same names. Without that flag the HTTP histogram keeps its dotted OTLP name and the request panels stay empty.
- **Metric panels don't need a datasource setting.** They use a `$datasource` variable that defaults to Grafana's default Prometheus-type datasource, and you can switch it from the dashboard.
- **The logs panel does need one**, because its backend decides the query language. With `loki`, it reads container stdout: `{namespace="<release namespace>", container="streamline"} | json | level=~"ERROR|WARN|CRITICAL"`. That query assumes your log shipper labels streams `namespace` and `container`, and that `log.app.format` is `json` (the chart's default). If your labels differ, set your own query in `grafanaDashboard.logs.query`. With `victorialogs`, it reads OTLP logs, the same way the subchart does.
- **The dashboard uid is `streamline`.** If you imported a copy by hand, delete it first, or it keeps the provisioned one from loading.
- With `networkPolicy.egress` on, a collector in another namespace needs its own rule in `networkPolicy.egress.to`.

---

## What to alert on

Reasonable starting points:

| Signal | Why |
| --- | --- |
| Any `CRITICAL` log line | Panic or invariant violation. Always real |
| `/health` not answering 200 | The process is down or not serving requests. It checks nothing else |
| Scheduled job `status: error` | Something broke; `last_error` says what |
| Scheduled job `status: skipped`, sustained | The job keeps running past its next tick: it takes longer than its interval |
| Rising `last_duration_ms` on `drift-check` | Storage getting slow |
| Repeated 401/403 in access logs | Someone probing, or a broken integration with a revoked key |
| Disk usage on `data_dir` | SQLite has nowhere to grow |

Job state is exposed at `GET /api/v1/schedules` — an easy target for a scripted check even without a metrics stack:

```bash
curl -sS -H "X-API-Key: $KEY" $SL/api/v1/schedules \
  | jq -r '.items[] | select(.status=="error") | "\(.name): \(.last_error)"'
```

For a bare liveness probe, `/health` needs no authentication and is deliberately excluded from the OpenAPI spec so it can't drift into being treated as API surface.
