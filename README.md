# LLMIO

English | [中文](README_cn.md)

LLMIO is a self-hosted Go gateway for OpenAI, Anthropic and Gemini. Route requests across providers by weight and inspect usage, latency and cost in the console.

[First request](#first-request) · [Deployment](#deployment) · [API endpoints](#api-endpoints) · [Development](#development) · [Wiki (中文)](wiki/Home.md)

**Stop and back up before upgrading.** The gateway no longer enforces real-time privacy policies. Startup deletes all policy and audit data, even for active policies. If you rely on these controls, keep traffic paused and [review the upgrade steps](#log-privacy-analysis).

## Quick start

### Docker

Use a Docker runtime and registry proxy that support OCI Zstd. Set `TOKEN` to a long random admin secret in your shell. An empty token disables both management and inference authentication. Keep port `7070` local; use a [TLS reverse proxy](wiki/Deployment.md#反向代理) for remote access.

```bash
docker run -d --name llmio \
  -p 127.0.0.1:7070:7070 -v "$PWD/db:/app/db" \
  -e GIN_MODE=release -e TZ=Asia/Shanghai \
  -e TOKEN="${TOKEN:?Set the admin token first}" \
  ghcr.io/enoch-robinson/llmio:latest
```

### First request

1. Sign in at <http://127.0.0.1:7070/> with `TOKEN`. In **Providers**, add an `openai` provider with its API base URL (e.g. `https://api.openai.com/v1`) and upstream API key.
2. In **Models**, create `gpt-4o-mini` as the client-facing name. Add an enabled association to that provider and an actual Chat Completions model ID your account can use. Set weight to `1`.
3. In **API Keys**, create an enabled AuthKey restricted to `gpt-4o-mini`. Set `LLMIO_API_KEY` to that key, not the admin or upstream secret. This request consumes upstream quota.

```bash
curl http://127.0.0.1:7070/openai/v1/chat/completions \
  -H "Authorization: Bearer ${LLMIO_API_KEY:?Set the client AuthKey first}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"Hello"}]}'
```

Check the reply and **Request Logs**. See the [illustrated setup](wiki/Getting-Started.md) and [protocol examples](wiki/API-Access.md) (Chinese).

**Personal ChatGPT OAuth (experimental):** Review the [requirements and setup](docs/chatgpt-oauth.md) before connecting in **Providers**. Requires `TOKEN`; encryption keys are managed automatically by default. **Existing all-model AuthKeys also gain access to published ChatGPT models.** Review permissions before upgrading. Subscription inference requires an AuthKey, not `TOKEN`. Set `LLMIO_CHATGPT_DISABLED=true` to disable the integration.

**QQ group: 1083599685**

## Live Demo

[Vercel demo](https://llmio-rust.vercel.app/) · Console token: `demo`. Explore three providers, two weighted models and a day of logs. **Do not enter real credentials.** Connectivity tests fail with the `sk-demo-*` placeholders. Recycling resets the temporary database; scheduled retention, compression and reclamation are disabled. [Demo deployment and limits](docs/vercel-demo.md).

## Architecture

![LLMIO Architecture](./docs/llmio.svg)

## Features

Clients include OpenClaw, Claude Code, Codex, Gemini CLI, Cherry Studio and Open WebUI.

- **REST API:** Streaming and non-streaming passthrough for OpenAI Chat Completions, Responses, Anthropic Messages and Gemini Native. [OpenAI Decisions](docs/openai-decisions.md) preserves per-question answers and probabilities for judgments, classification and scoring.
- **Routing:** `balancers/` supports weighted random selection or priority, with filters for tools, structured output and multimodal input, rate-limit fallback, per-model circuit breakers and provider connectivity tests. See [Protocol Bridge](#protocol-bridge) and [Custom Headers & Session Keys](#custom-headers--session-keys).
- **Console:** React, TypeScript, Tailwind and Vite power the dashboard, quickstart, provider and model routing, keys, settings, [quota & balance](#quota--balance), [time-of-day pricing](#time-of-day-pricing) and [usage analytics](#usage-analytics) with multi-select filters.
- **Access:** Enable or disable each client key, set expiry, allowed models and IO recording. Track use count and last use; filter logs and analytics by key.
- **Logs:** Inspect TraceID, provider, model, proxy/first-chunk/completion times, TPS, input/cached/output tokens and cost (configurable CNY or USD per million tokens). Multi-select filters narrow results. Inspect recorded requests and responses or compare up to 6 logs in cache-prefix order.
- **Sessions:** Send `session_id` in the request body (OpenAI SDK: `extra_body`). Search in the console or via `GET /api/logs?session_id=`.
- **Storage:** Pure Go SQLite stores configuration and logs. Set retention and automatic cleanup in Settings (checked hourly); run cleanup manually and view history in Request Logs. See [Database Compression & Space Reclamation](#database-compression--space-reclamation).

## Deployment

**Database requirement:** Startup initializes empty databases and migrates [supported SQLite schemas](docs/db-schema.md). It rejects unknown schemas and newer database versions.

Use [Docker](#docker), Compose or a binary. Before upgrading, check image compatibility and back up `./db` (credentials and logs). The image downloads the pinned ChatGPT OAuth helper on demand and verifies SHA256. Offline, mount trusted helpers at `/app/helpers:ro` and set `LLMIO_AUTH_HELPER_DOWNLOAD=0`.

### Docker Compose (Recommended)

Export `TOKEN` in your shell and create `docker-compose.yml`:

```yaml
services:
  llmio:
    image: ghcr.io/enoch-robinson/llmio:latest
    ports:
      - "127.0.0.1:7070:7070"
    volumes:
      - ./db:/app/db
    environment:
      - GIN_MODE=release
      - TOKEN=${TOKEN:?Set the admin token first}
      - TZ=Asia/Shanghai
```
```bash
docker compose up -d
```

Next: [first request](#first-request).

### Local Run

Extract your platform’s app archive from [this fork’s Releases](https://github.com/enoch-robinson/llmio/releases) ([Linux amd64 example](wiki/Deployment.md#发布包)). Keep `helpers/` beside the executable. No matching archive? Use GHCR or `make build`. Restrict access before starting: the binary listens on all interfaces by default.
```bash
GIN_MODE=release TOKEN="${TOKEN:?Set the admin token first}" ./llmio
```

LLMIO creates `./db/llmio.db`; grant the service account read/write access to `./db`. See [SQLite write scheduling, queue metrics and lock diagnostics](docs/sqlite-concurrency.md).

> Since `v0.10.4-enoch.3`, images use `distroless/static-debian12` instead of Alpine: one static binary, no shell (`docker exec -it <container> sh` won’t work). They still run as root for writable bind mounts. Use `docker logs`, `/api/metrics/*` or the host’s `db` mount. Check the filesystem **on the host** with `findmnt -T <mounted db dir>` (`docs/db-wal-evaluation.md` §7.2, item 3).

## Environment Variables

| Variable | Description | Default | Notes |
|---|---|---|---|
| `TOKEN` | Admin token. Empty disables management and inference authentication | None | Required for public access |
| `LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE` | Migrate clients to separate AuthKeys before setting `false` to block inference with the admin token, even as an identical AuthKey | `true` | Empty or invalid values mean `false` |
| `LLMIO_TRUSTED_PROXIES` | Comma-separated trusted proxy IPs or CIDRs; use `none` for direct connections | `127.0.0.1/32,::1/128` | Invalid lists or all-address ranges fall back to loopback |
| `LLMIO_ADMIN_AUTH_FAIL_LIMIT` | Failed admin attempts per client in the sliding window | `10` | `0` disables, maximum `1000` |
| `LLMIO_ADMIN_AUTH_FAIL_WINDOW` | Failed admin authentication window | `1m` | `1s` to `24h` |
| `GIN_MODE` | Gin runtime mode | `debug` | Use `release` in production |
| `LLMIO_SERVER_PORT` | Server listen port | `7070` | Service listen port |
| `LLMIO_DISCOVERY_AUTO` | Automatically enrich public model capabilities | `true` | Follows the model auto-fill policy. Set to `false` to disable discovery downloads and enrichment without changing form auto-fill or manual overrides |
| `TZ` | Timezone for logs and scheduling | Host default | Recommend explicit setting in containers (e.g. `Asia/Shanghai`) |
| `LOG_LEVEL` | Minimum level for application logs (`debug` `info` `warn` `error`) | `info` | Per-request details (request routing, provider selection) are logged at debug; set to `debug` temporarily while troubleshooting |
| `DB_COMPRESS` | Store newly written request bodies in compressed form | `true` | Setting it to `false` affects new rows only; previously compressed rows remain readable |
| `DB_VACUUM` | Run SQLite VACUUM once on startup | Disabled | Set to `true` to enable. VACUUM takes an exclusive write lock and needs free disk of about 2× the database size |
| `DB_AUTO_VACUUM_REBUILD` | Rebuild an existing database on startup to enable incremental space reclamation | `auto` | `auto` sets `auto_vacuum` on empty databases only; `on` converts an existing database with a single VACUUM (minutes, exclusive write lock, 2× disk required); `off` never modifies it. Any other value is treated as `auto` |
| `DB_WAL` | Switch SQLite to WAL journal mode with `synchronous=NORMAL` | Disabled | Only open on local filesystems (not NFS/SMB). Evaluation, switch/rollback steps and the real-machine checklist: [docs/db-wal-evaluation.md](docs/db-wal-evaluation.md) |
| `LLMIO_QUOTA_CONFIG` | Path of the quota configuration file | `./db/quota.config.json` | Changes only the file location; its contents (credentials included) are read and written by the console and never stored in the database |
| `LLMIO_QUOTA_ALLOW_WRITE` | Whether quota write endpoints are enabled | Writes allowed | Only the exact value `false` (case-sensitive) switches to read-only mode, where every write endpoint under `/api/quota` returns 403; test runs change no state and are unaffected |

> For the full description, console entry point and admin endpoints, see [Database Compression & Space Reclamation](#database-compression--space-reclamation).

### Management authentication and proxies

Management endpoints accept `X-LLMIO-Admin-Token: <TOKEN>` and fall back to `Authorization: Bearer <TOKEN>` only if the dedicated header is absent. Empty, repeated or incorrect dedicated headers fail. Forward the dedicated header, `If-Match` and the `Retry-After` response without logging credentials. `/api/v1/models` and `/api/v1/model/*` use inference credentials instead.

Trust only controlled proxies and overwrite inbound `X-Forwarded-For` and `X-Real-IP` at the edge. Configure non-loopback proxy addresses (including container proxies) to avoid a shared limit. Failed nonempty credentials count per process and IPv4 address or IPv6 `/64`. Once the limit is reached, subsequent credentialed management requests receive `429`; wait `Retry-After` seconds. Restart after configuration changes.

## Log privacy analysis

The startup transaction drops `privacy_revisions` and `privacy_events`, including active policies, revision history, original audit excerpts and feedback. It preserves ordinary application data, request logs and stored IO. It does not remove key files or backups from disk.

Stop all writers, back up the entire data directory (including hidden files) and any external keys, and keep the old build. Test startup and restart on a separate copy. To recover, stop the service, preserve any newer writes separately and restore the pre-upgrade backup with matching keys and the old build. Switching binaries alone cannot restore deleted data. Starting the new build on the restored database repeats the deletion.

Privacy-based routing, request masking, response restoration, OCR, auditing and the old management endpoints (including status) are gone. Sensitive content may reach primary or fallback providers and may be stored when IO logging is enabled. Review destinations, AuthKey IO settings and replacement safeguards before resuming traffic.

The only remaining privacy endpoint is `POST /api/privacy/analyze/:id`. With an admin `TOKEN`, open a log’s IO details to check stored input for explicit credentials and email addresses. Mark confirmed findings, false positives or missed categories in the current view and copy the report for an Agent. This check does not affect forwarding. No findings does not mean the input is safe.

## Protocol Bridge

Chat Completions and Messages can both use `openai` and `anthropic`. Each attempt translates only if protocols differ. With **Prefer the same protocol** enabled (default per model), only matching providers compete if available; otherwise translation is the fallback. Disable it to weight both protocols together.

Responses and Chat share a catalog, but neither Responses nor Gemini uses the bridge. The separate ChatGPT adapter supports Chat and Responses.

- **Translation** covers request bodies, non-streaming replies, tools, stop reasons, token accounting and OpenAI chunks ↔ Anthropic `message_start` / `content_block_*` / `message_delta` / `message_stop`.
- **To Anthropic:** `json_object` and `json_schema` map to `output_config.format`. Missing required `max_tokens` defaults to 8192 (`defaulted_max_tokens`).
- **Limits:** `n>1`, unknown `response_format.type`, non-zero penalties or requested logprobs reject that candidate. The router tries another. Dropped fields such as `top_k`, `thinking` and `reasoning_content` get individual log codes.
- **Diagnostics:** Log details show “Upstream Protocol” and explain codes under “Protocol Bridge”. The backend emits a `protocol bridged` warning.

[Field mappings, defaults and streaming state machine](docs/protocol-bridge.md) · End-to-end tests: `e2e/run_matrix.py`.

## Custom Headers & Session Keys

- **Per association:** Header values expand `{{session}}`, `{{session_id}}`, `{{model}}`, `{{provider_model}}`, `{{trace_id}}`, `{{auth_key_id}}` and `{{uuid}}` per request. Values without `{{` and unknown placeholders stay literal. Empty results become random strings.
- **Session priority:** `{{session}}` uses body `session_id` → inbound `x-opencode-session` / `x-session-id` / `session_id` → hash of key ID, model and first user message → random ID. The hash stays stable across turns but identical openings can share it. `{{session_id}}` reads only the body.
- **Why:** OpenCode can return 400 for missing or empty session headers. Hardcoding one value merges clients and conversations, risking context leaks and cache overwrites.
- **Precedence:** Provider settings > custom headers > optional client passthrough. Client credentials never pass through. Even custom headers cannot restore `X-LLMIO-Admin-Token` or `Accept-Encoding`; Go must negotiate encoding for transparent decompression.

## Database Compression & Space Reclamation

Three `chat_ios` columns account for nearly all log volume: `input`, `of_string` and `of_string_array`. Coding clients resend history, repeating passages hundreds of times across rows. Per-row compression misses shared prefixes and fewer than 1% of rows are byte-identical, so LLMIO deduplicates chunks globally.

### Migration: rewriting historical bodies into compressed form

- **Chunking and deduplication**: Bodies are split on content-defined boundaries into chunks averaging
  4 KiB (FastCDC rolling hash); chunks with identical content are stored once, and each row keeps only its
  own sequence of chunk IDs. Chunks are packed into 256 KiB groups with one compressed frame per group;
  reads decompress by group and keep a 32 MiB group cache in memory.
- **Row-wise frames**: The `of_string` and `of_string_array` columns do not use the chunk table; they are
  stored as row-wise compressed frames.
- **Lossless**: Chunk contents plus each row's chunk-ID sequence reconstruct the original bytes exactly.
  A frame starts with a 16-byte self-describing header (magic, version, codec, raw length), and plain text
  and frames may be mixed in the same column. The read path trusts only the header and falls back to
  plain text whenever the answer is uncertain: a valid JSON body can never begin with `0x00`, which is the
  first byte of the frame magic.
- **How migration runs**: Historical rows are rewritten **in place** and committed in batches (64 rows /
  32 MiB by default, one transaction per batch). The service stays up throughout: reads are unaffected and
  a write request waits at most one batch. Migration can be paused at any time; after an interruption
  (process killed, power loss) it resumes from its watermark, and already migrated rows are not processed
  twice. Newly written rows are stored compressed as soon as `DB_COMPRESS` is enabled, without waiting for
  the historical migration to finish.
- **Quiescence window**: Rows written within the last 60 seconds are skipped by default (`quiesce_sec`) so
  that rows still being written are not touched.
- **Rollback**: All compressed bodies can be restored to plain text. This resets migration progress and
  makes the database file significantly larger; returning to the compressed form then requires a full
  migration again.

### Space reclamation: returning freed pages to the filesystem

SQLite deletes return pages to the free list. With `auto_vacuum=0` the file does not shrink and incremental controls are disabled. Writes waiting longer than the 5-second busy timeout fail.

- **Routine cleanup:** Incremental reclamation runs online without extra disk or data changes. Reads continue; you can stop between batches and repeat. A single round runs up to 90 seconds, defers remaining pages and **can time out writes**. Continuous mode pauses 0.1 seconds between batches to let queued writes through.
- **After migration, rollback or bulk deletion:** For large gaps, schedule downtime for a faster, single-pass **VACUUM**. It works in any `auto_vacuum` mode, blocks reads and writes, and **cannot be stopped**. Disk preflight requires twice the database size plus 64 MiB free. Duration depends on live data: the same 7 GiB file took 895 ms almost empty and 56 seconds full.

**Enabling incremental reclamation:** New databases use `auto_vacuum=INCREMENTAL` (2) before table creation, without a rebuild. Existing databases stay unchanged unless `DB_AUTO_VACUUM_REBUILD=on` requests one exclusive VACUUM before listening (about a minute for 7 GiB in testing). Insufficient space skips conversion, logs the reason and allows startup.

**Batch sizing:** The driver ignores the pragma argument, reclaiming one page per statement. Transactions start at 64 statements and adapt between 16 and 512 to target 2.5 seconds. The same 512 statements took 1.1 seconds on one database and 8.9 on another.

### Console

**Settings → Database Compression** shows migration progress, compression ratio, file size and reclaimable space. Use **Start migration**, **Pause** or **Revert to plaintext**. **Reclaim space** and **Compact now** show their respective write and downtime risks before confirmation.

- **Adjust policy:** automatic migration, rows and bytes per batch, pause and quiescence window.
- **Reclaim policy:** automatic reclamation, minimum reclaimable space and check interval.
- Hover over or focus **?** for limits and handling of out-of-range values.

### Admin endpoints

| Path | Method | Description |
|---|---|---|
| `/api/logs/compression` | GET | Migration status and progress, migration policy, reclamation policy, database statistics, the last reclamation result, and which maintenance task is running right now |
| `/api/logs/compression/policy` | PUT | Set migration policy (batch size, pause between batches, quiescence window, background auto-advance) |
| `/api/logs/compression/run` | POST | Start migration |
| `/api/logs/compression/pause` | POST | Pause migration (takes effect after the current batch completes) |
| `/api/logs/compression/decompress` | GET | Query rollback progress |
| `/api/logs/compression/decompress` | POST | Roll back to plain text |
| `/api/logs/compression/reclaim` | POST | Reclaim space. Body `{"continuous": true}` reclaims until finished; an empty body runs a single round (up to 90 seconds) |
| `/api/logs/compression/reclaim/stop` | POST | Stop reclamation (takes effect after the current batch completes) |
| `/api/logs/compression/reclaim/policy` | PUT | Set reclamation policy (minimum reclaimable space, check interval) |
| `/api/logs/compression/vacuum` | POST | Rebuild the whole database (VACUUM) in the background. Rejected before it starts unless free disk is at least 2× the database size, and while another reclamation is running |

All of these require console authentication (`Authorization: Bearer <TOKEN>`). Out-of-range values are
clamped to the accepted range instead of being rejected:

| Parameter | Accepted range | Out-of-range behaviour |
|---|---|---|
| Rows per batch `batch_rows` | 1–4096 | Below 1 falls back to the default 64; above 4096 becomes 4096 |
| Bytes per batch `batch_bytes` | up to 1 GiB | Below 1 falls back to the default 32 MiB; above becomes 1 GiB |
| Pause between batches `batch_interval_ms` | 0–5000 ms | Negative values become 0 |
| Quiescence window `quiesce_sec` | 0–86400 s | Negative values become 0 |
| Minimum reclaimable space `min_bytes` | 0–1 TiB | Negative values become 0 |
| Check interval `check_interval_sec` | 60–86400 s | Below 60 becomes 60 |

### Caveats

- **Body columns must not be used for SQL text comparison.** A compressed row stores a binary frame, so
  `LIKE`, `json_extract` and similar queries against the body will not match. To read a single chat IO
  entry, use `GET /api/logs/:id/chat-io`, which transparently restores the body.
- **Migration and reclamation share one maintenance lock** and never run at the same time. Scheduled log
  cleanup skips its round while either of them is running.
- **Confirm that a usable backup exists before migrating.** `db/llmio.db.bak` is detected automatically;
  if it is missing or smaller than the current database, the console asks for confirmation and records the
  run as performed without a backup.
- `DB_COMPRESS=false` stops compression of **newly written rows** only; previously compressed rows remain
  readable.

Compression ratio and duration depend on the corpus. On a copy of a production database of 12,483 rows
(5.64 GiB of bodies) the development machine measured: 36 seconds for the migration, 7.06 GiB → 1.47 GiB
for the database file after VACUUM, and roughly 1,500 pages/second for incremental reclamation.

Measurements: [read baseline](docs/db-compression-phase0.md), [chunk deduplication](docs/db-compression-phase3.md), [migration scheduling](docs/db-compression-phase4.md), [storage and reclamation](docs/db-compression-phase5.md), [backfilling both response columns](docs/db-compression-phase6.md), [adaptive batches and rebuild impact on writers](docs/db-compression-phase7.md), [frame safety](docs/db-compression-safety.md) and [why per-row gzip used too much space](docs/db-compression-replacement-evaluation.md).

## Quota & Balance

List data sources under `sources` in the configuration file. Unknown fields cause a read error. Scripts submit results with `output({used: 1, total: 2})`. `console.log` is for diagnostics only. When enabled, `fetch` returns synchronously with parsed JSON in `res.json`.

Normalizes the many different "usage / balance" APIs of upstreams into one structure: any two of used,
total and remaining derive the third, the status follows from the used percentage and the remaining value,
and the tightest item is surfaced as a page-level summary. Display text is rendered server-side.

Three kinds of data source:

- **Built-in adapters**: `deepseek` (balance), `moonshot` (balance), `scnet` (National Supercomputing Center
  TokenPlan, login-based), `opencode` (plan, login-based), `commandcode` (Command Code plan quotas plus the
  subscription period, Bearer API key) and `custom` (a generic endpoint whose path you supply, read through
  `itemsPath` plus a field mapping). Login-based adapters need their credentials in the source's own `env`
  (keys `SCNET_USER` / `SCNET_PASS` and `OPENCODE_COOKIE` / `OPENCODE_ORG_ID`): those upstreams require a real
  login and session, which a script cannot reproduce, so they live in Go. `commandcode` reads its API key from
  the source's `apiKey` and hits two endpoints in one refresh — `/alpha/billing/credits` for the 5-hour, weekly
  and monthly credit windows, and `/alpha/billing/subscriptions` for the plan id, status and period end (the
  monthly cap is derived from the plan id). Usage scripts that may issue a single request have to pick one of
  the two; this adapter shows all three used windows and the plan period on the same card. The subscription
  call is best-effort: when it fails the monthly row degrades to a remaining-only entry.
- **HTTP**: configuration only, no code — URL, method, query, headers, body and auth style
  (`bearer` / `header` / `basic` / `none`), with `{{apiKey}}`, `{{baseUrl}}`, `{{id}}` and `{{name}}`
  placeholders.
- **Script**: a piece of JavaScript (goja, ES5.1 baseline) run in a separate child process, with a
  30-second timeout by default. The only globals available are `console`, `output()`, the source's own
  `env` allow-list and, when explicitly enabled, `fetch`; there is no `require`, no filesystem and no child
  process. `fetch` is off by default; when on it allows http/https only, rejects loopback and private
  addresses, and re-validates on every redirect (at most 5 hops). The engine has no heap cap — isolation
  comes from the process boundary, so a runaway script only affects its own child process and is killed on
  timeout, leaving the gateway unaffected.

Credentials live in `./db/quota.config.json` (change the location with `LLMIO_QUOTA_CONFIG`; mode 0600,
written atomically) and are never stored in the database. Configuration returned by the API is always
masked, and masks are resolved back to the stored values on save.

Results are cached server-side per source with a TTL of the global refresh interval (10 seconds minimum),
and **only successful results are cached** — a failure never fills the cache. There is no background
refresh thread: data is fetched only when a request asks for it. Auto-refresh in the page is a separate
layer (0–600 seconds, off by default) that does not call upstreams while the page is hidden and refreshes
immediately when it returns to the foreground.

Admin endpoints (`Authorization: Bearer <TOKEN>`):

| Path | Method | Description | Write permission |
|---|---|---|---|
| `/api/quota/config` | GET | Configuration (credentials masked), the built-in adapter list, the config file path, whether writes are enabled, the default refresh interval and warning threshold | Not required |
| `/api/quota/config` | PUT | Change the global refresh interval and warning threshold | Required |
| `/api/quota/sources` | POST | Add a data source | Required |
| `/api/quota/sources` | PUT | Update a source by id; an unknown id is not silently turned into an insert | Required |
| `/api/quota/sources/:id` | DELETE | Delete a source | Required |
| `/api/quota/run` | POST | Fetch every enabled source; `force=true` bypasses the cache, `ids=a,b` runs only the listed sources | Not required |
| `/api/quota/sources/:id/refresh` | POST | Force-refresh a single source | Not required |
| `/api/quota/test` | POST | Test-run a source that has not been saved; nothing is written to disk or cache | Not required (stays available in read-only mode) |

The defaults are a 120-second refresh interval and an 80% warning threshold. The console's "Quota" page
provides the balance panel (source cards, status badges, latency, collapsible hidden items) and the source
editor. Card style can be a progress bar, a usage ring, a bar comparison or plain text; display names and
chart styles are kept per source and per item in the browser, not on the server.

## Time-of-Day Pricing

- **Terms live on the model–provider association**: one upstream discounting while another charges peak
  rates at the same moment is a commercial term of that upstream, so the multiplier is stored on the same
  row as the base prices it multiplies. Only the workday calendar is global.
- **What a term contains**: a multiplier per period (1 meaning unchanged), optionally restricted to days of
  the week and to workdays / rest days. Terms are matched in order, the first hit wins, and no hit means a
  multiplier of 1.
- **How cost is computed**: when a request starts, the multiplier is applied to all three prices (input,
  cache read, output) at once, and the resulting **effective prices** plus the name of the matched period
  are stored with the log — so editing terms later never rewrites historical cost.
- **Workday calendar**: maintained on a card of the console's Settings page; defaults to `Asia/Shanghai`,
  Monday to Friday. Holidays and adjusted workdays can be synced per year (an external fetch, falling back
  to built-in data; when neither is available the endpoint returns 502 and the calendar is left untouched).
  Re-syncing the same year replaces it wholesale and is idempotent.
- Admin endpoints: `GET|PUT /api/peak-calendar`, `POST /api/peak-calendar/preview` (replays the terms in
  the request body over the coming days, 7 by default, range 1–31) and
  `POST /api/peak-calendar/holidays/sync` (syncs the given year, the current one by default).

## Usage Analytics

- **One endpoint**: `GET /api/metrics/stats` returns the whole slice in a single request, so charts cannot
  drift apart by asking separately; `GET /api/metrics/granularities` lists the available granularities.
- **Time**: granularities `5m / 15m / 30m / 1h / 2h / 6h / 12h / 1d / 7d`; `auto` picks one from the span
  (targeting about 60 buckets). Ranges include presets (today / yesterday / last 24 hours / last 7 days /
  last 30 days) and a custom range; the default is the last 7 days.
- **Five views**: trend (requests and tokens), breakdown (model / provider / model × provider / key /
  request name / User-Agent), latency (first-chunk distribution and percentiles, TPS and proxy time, TPS
  and slowest leaderboards), errors (grouped by category with the affected upstreams, models and samples),
  and model performance (nine sortable columns, switchable between model / provider / model × provider).
- **Filters**: provider, upstream model, key ID, request name, User-Agent and status all match exactly.
  Options come from the unfiltered window.
- **Agent handoff**: copy a Markdown summary of the loaded results or preview and copy JSON. The browser
  generates the summary without sending it to a model. It includes aggregates, timestamps and anonymous
  groups, not request bodies, raw errors or filter values. Review before sharing: volume and cost can
  themselves be sensitive.
- **Previous period**: fetch the immediately preceding interval of equal duration with the same filters
  on demand. For example, 00:00–10:00 today compares with 14:00 yesterday–00:00 today, not all of
  yesterday. Truncated windows do not represent full-period totals.
- **Contributions**: expand snapshot details after loading the previous period. Failure counts, tokens
  and comparable costs use matched providers from each period's top five. Residual changes go to Other.
  Traffic effects use the previous failure rate; rate effects use current completed attempts. When status
  filters exclude successes or failures, only count changes are available. This arithmetic breakdown
  does not establish causality.
- **Snapshot files**: download the versioned JSON in details and load it locally to compare with the
  current window. It contains current aggregates and filter counts, not filter values. This is a different
  format from the JSON copied for agents. Nothing is uploaded; removing a comparison leaves the file on disk.
- **Drill down**: open all errors from the dashboard, then view matching logs from Analytics. The window
  and filters travel in navigation state, not the page link. The errors view limits logs to failures.
  Return to Analytics to resume the original filters or exit the scope for the regular log view.
- **Billing**: when `kpi.mixedCurrency` is `true`, ignore all `cost` fields in the response. Legacy
  numbers are preserved for compatibility, not converted. Filter to a single currency before comparing costs.
- **Detail limit**: at most 200,000 logs are loaded per request; when the limit is hit, the page shows a
  truncation notice at the top.
- **Request diagnostics**: copy a redacted report from log details. A failed request can be paired with
  a success on the current page with the same request name and upstream model, not necessarily the same
  workload. Request comparison needs two distinct recorded inputs to identify a prefix divergence.
- **Session insights**: groups on the current page require both a key ID and an explicit request body
  `session_id`. Attempts sharing a trace count as one request with the largest retry index; rows without
  a trace count individually. Usage and cost cover successes only. Changes in input size are clues, not
  evidence of an entire session or task outcome.

## Development

[makefile](makefile) · [Local checks](docs/commit-check.md) · [Development and testing](wiki/Development.md) · [Branch and release procedures](docs/fork-maintenance.md)

Use the Go version in [go.mod](go.mod) and the Bun version in [webui/package.json](webui/package.json). Develop on short-lived branches from `origin/main` and open PRs against this fork’s `main` for integration and release. `master` only mirrors upstream.

```bash
git clone https://github.com/enoch-robinson/llmio.git
cd llmio
make doctor
make setup
make dev
```

- **Local:** <http://127.0.0.1:5173/>, loopback API `17070`, `.artifacts/dev.db`. `make preview` uses a disposable database (login `preview`). Neither mode needs `webui/dist`.
- **Production:** `make build` embeds the UI. `make run` (`go run .`) needs `make webui` first. By default it opens the **real database** and listens on all interfaces. Set `TOKEN` and restrict access.
- **Frontend:** Setup freezes `webui/bun.lock` and disables install scripts. Keep Radix layer and scroll lock overrides to avoid duplicate modal state. In `webui/` use `bun run test` (Vitest, not Bun’s runner) or `bun run test:coverage` ([thresholds](webui/vitest.config.ts)).
- **Tests:** `make check` (lint, types, vet), `make test-tools` (Bun and Python 3), `make test` (tools, Go and UI). Go only, no `dist`: `go test -tags=devui ./...`.
- **Checks:** `make check-plan` only previews scope. Review staged changes before `make commit-check`. Releases require fresh `make ci` results (`.artifacts/checks.jsonl`). Authorize commit, push and release separately.
- **Acceptance:** [Bridge matrix](wiki/Development.md#协议互转端到端测试) defaults to a local stub without credentials; `--upstream opencode` consumes quota. [Storage checks](wiki/Development.md#其他验收脚本) verify compression and `auto_vacuum` on disk and measure write failures and delays during rebuilds. Use isolated copies only; `--leave` keeps a pre-rebuild instance for manual tests.
- **[Push and PR checks](.github/workflows/test.yml):** frontend lint, coverage and build, `gofmt`, `go vet`, Go tests (≥70% coverage) and single-binary build.

## API Endpoints

[Client examples](wiki/API-Access.md) · [Management API](wiki/Management-API.md) · [Model and provider setup](wiki/Providers-and-Models.md)

| Provider | Path | Method | Description | Auth |
|---|---|---|---|---|
| OpenAI / OpenRouter | `/openai/v1/models`, `/openai/v1/models/{id}` | GET | List or retrieve models with OpenRouter capability fields | Bearer Token |
| OpenRouter | `/api/v1/models`, `/api/v1/model/{id}` | GET | List or retrieve a model (`data` envelope) | Bearer Token |
| LiteLLM | `/v1/model/info`, `/openai/v1/model/info` | GET | Capabilities and public prices, optionally `?model={id}` | Bearer Token |
| OpenAI | `/openai/v1/chat/completions` | POST | Create chat completion | Bearer Token |
| OpenAI | `/openai/v1/responses` | POST | Create response | Bearer Token |
| OpenAI | `/openai/v1/decisions`, `/v1/decisions` | POST | Decisions (non-streaming) | Bearer Token |
| Anthropic | `/anthropic/v1/models`, `/anthropic/v1/models/{id}` | GET | List or retrieve models | x-api-key or Bearer Token |
| Anthropic | `/anthropic/v1/messages` | POST | Create message | x-api-key or Bearer Token |
| Anthropic | `/anthropic/v1/messages/count_tokens` | POST | Count tokens | x-api-key or Bearer Token |
| Anthropic | `/anthropic/api/event_logging/batch` | POST | Accept Claude Code batch event reports and acknowledge them (contents are not stored) | No auth |
| Gemini | `/gemini/v1beta/models`, `/gemini/v1beta/models/{id}` | GET | List or retrieve models | x-goog-api-key |
| Gemini | `/gemini/v1beta/models/{model}:generateContent` | POST | Generate content | x-goog-api-key |
| Gemini | `/gemini/v1beta/models/{model}:streamGenerateContent` | POST | Stream content | x-goog-api-key |
| Generic | `/v1/models`, `/v1/models/{id}` | GET | Same list and details as `/openai/v1/models` | Bearer Token |
| Generic | `/v1/chat/completions` | POST | Create chat completion (compat) | Bearer Token |
| Generic | `/v1/responses` | POST | Create response (compat) | Bearer Token |
| Generic | `/v1/messages` | POST | Create message (compat) | x-api-key or Bearer Token |
| Generic | `/v1/messages/count_tokens` | POST | Count tokens (compat) | x-api-key or Bearer Token |

### Model discovery

Set an OpenAI-compatible base URL to `http://localhost:7070/v1` or `/openai/v1`. The same `/models` response includes OpenAI fields plus OpenRouter's `architecture`, `supported_parameters`, `endpoints` and optional `context_length`, `top_provider` and `pricing`. Where supported, select discovery format `openrouter` to read these fields or `litellm` for `/model/info`. `/api/v1` is an OpenRouter discovery alias only, not an inference base URL. Namespaced IDs also work at `/v1/model/org/model` and `/openai/v1/model/org/model`. For Claude Code, set `ANTHROPIC_BASE_URL=http://localhost:7070/anthropic` and `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1`; the client applies its own ID filters.

Discovery requests only read local configuration and in-memory catalogs. Results follow display order and include only logical models permitted by the key with an enabled compatible route, including protocol translation. Missing and unauthorized details both return 404. Chat takes precedence when both Chat and Responses are configured; use `?endpoints=/v1/responses` or `?endpoints=/v1/chat/completions` for a specific endpoint's models and capabilities. A Responses-only route does not make a model callable through Chat Completions. Anthropic's `capabilities.tool_use` is an extension, not server-side tools.

**OpenCode V2**: go to **Developer Quickstart → OpenCode** and select an enabled, unexpired API key. Responses is the default. In advanced settings, you can select multiple protocols and turn **Show only native models** on or off.

- **New configuration:** download `opencode.json` if you don't already have a configuration file.
- **Merge an existing configuration:** select `opencode.json` or `opencode.jsonc`. The browser merges it locally without uploading or overwriting the original. Review the additions and download `opencode.merged.jsonc`. The copy retains any existing credentials, so don't share or commit it.

You can also copy the `providers` snippet into your existing `providers` object. Use an unused provider ID and don't overwrite the file. Generated entries reference an environment variable, not the key itself. Set the variable listed in `env` for the OpenCode service (`LLMIO_API_KEY` below, or `LLMIO_HK_API_KEY` for `llmio-hk`) to the selected key. Choose a model in `/models` without changing your configured default.

```json
{
  "providers": {
    "llmio": {
      "name": "LLMIO",
      "package": "@opencode/ai/providers/openai-compatible/responses",
      "env": ["LLMIO_API_KEY"],
      "settings": {"baseURL": "http://localhost:7070/v1"},
      "discovery": {"format": "litellm", "path": "/v1/discovery/responses/model/info"}
    }
  }
}
```

Single selections include translated models by default, preserving existing configurations. For multiple selections, the console adds `-responses`, `-chat` or `-anthropic` to the provider ID. All entries share the base ID's environment variable. Enter the gateway's OpenAI URL (`/v1` or `/openai/v1`); the console preserves reverse proxy prefixes and switches to `/anthropic/v1` for Messages. Discovery paths are host-relative.

| Protocol | `package` (after `@opencode/ai/providers/`) | Default `discovery.path` | Native routes |
|---|---|---|---|
| Responses | `openai-compatible/responses` | `/v1/discovery/responses/model/info` | OpenAI Responses or ChatGPT OAuth |
| Chat Completions | `openai-compatible` | `/v1/discovery/chat/model/info` | OpenAI Chat |
| Anthropic Messages | `anthropic-compatible` | `/anthropic/v1/discovery/model/info` | Anthropic |

Multiple selections default to **native only**, replacing the final `/model/info` with `/native/model/info`. This filters the key's model list and capabilities, not inference routing. Models with multiple native routes can still appear under multiple providers. With this option off, Chat and Anthropic can also discover each other's models through translation, and Chat includes ChatGPT OAuth. A chained gateway only lists its own routes, not its upstream's catalog.

All three endpoints use `litellm`. OpenCode 2.6.7 recognized context and output limits and `reasoning_effort_levels` on the original OpenAI endpoints. Model changes require no config edits, but [periodic refresh](https://opencode.ai/docs/providers#gateway-model-discovery) can lag. Static `models` entries take precedence, so use a new provider ID and a dedicated environment variable when migrating. Only use trusted gateway URLs.

Use `openai` for ID-only discovery. For an unfamiliar logical ID, this format ignored the 72,000 context and 7,000 output limits returned by `/models` and displayed client defaults of 200,000 and 32,000. The other two formats may also display client defaults when the gateway omits limits.

**Automatic metadata and overrides**

- When adding or editing a model, the console previews reference capabilities by name via `POST /api/model-meta/resolve`. It uses enabled general catalogs and verified model rules. Previews never become manual overrides or published prices. Unrecognized aliases are still allowed. Actual discovery depends on routes, protocol and manual overrides. The OpenCode endpoints explicitly return an empty effort list when no levels can be advertised, suppressing generic client variants.
- At startup and every 15 minutes, when routes are enabled and model autofill is on, LLMIO checks the models.dev and LiteLLM sources selected in `model_autofill_policy.sources`. It fetches full public catalogs in the background without sending model names or credentials. Snapshots are cached for 24 hours and retained on refresh failure. Cold starts serve configured capabilities and overrides immediately. Set `LLMIO_DISCOVERY_AUTO=false` to disable discovery prefetch and enrichment independently of the association form.
- Only strong provider and model matches qualify. For enabled routes including backups, take the smallest context and output limits independently; an unknown value prevents an automatic claim for that limit. PDF, reasoning and efforts require common support, defaults must agree, and translated protocols do not automatically advertise PDF or reasoning. Tools, vision and structured output follow route settings, favoring combinations on a single route in that order. Discovery is not a live health check.
- Expand public discovery settings in the model editor to override individual fields. Clear a field to restore automatic values. `reasoning_efforts` accepts `none/minimal/low/medium/high/xhigh/max`; a nonempty list implies reasoning and must include the default, if given. Do not specify efforts with reasoning disabled.

Lists default to all results. Use `limit` and `after` for OpenAI, `limit` and either `after_id` or `before_id` for Anthropic, or `pageSize` and `pageToken` from `nextPageToken` for Gemini. Page sizes range from 1 to 1000.

Admins can also include **public** metadata in the usual `POST /api/models` or `PUT /api/models/{id}` body (create example below). Supplying `discovery` replaces the entire object; omit it or send `null` to preserve it, or `{}` to clear overrides. Display names default to the logical ID. Internal remarks, upstream IDs and purchase costs are not published. Limits are tokens (0 means no override). Only manually declared prices are published, configured in USD per million tokens and returned as USD per token; omitted means unknown and explicit zero means free. These declarations do not change routing, billing or limits.

```json
{
  "name": "org/chat", "max_retry": 3, "time_out": 60,
  "discovery": {
    "display_name": "Chat", "description": "General chat",
    "context_limit": 64000, "output_limit": 8192, "reasoning": true,
    "supports_pdf_input": true, "reasoning_efforts": ["high", "xhigh"],
    "default_reasoning_effort": "high",
    "input_price": 2.5, "output_price": 7, "cache_read_price": 0.5
  }
}
```

### Authentication

Use the client AuthKey from your [first request](#first-request). The examples list models; [sending a message](wiki/API-Access.md#anthropic-messages) requires `POST` and a JSON body.

#### 1. OpenAI‑style endpoints (Bearer Token)
Applies to `/openai/v1/*` and OpenAI‑compatible endpoints under `/v1/*`.
```bash
curl -H "Authorization: Bearer $LLMIO_API_KEY" http://localhost:7070/openai/v1/models
```

#### 2. Anthropic‑style endpoints (x-api-key or Bearer Token)
Accepts both: Claude Code sends `x-api-key` when `ANTHROPIC_API_KEY` is set and `Authorization: Bearer` when `ANTHROPIC_AUTH_TOKEN` is set. If both headers are present, `x-api-key` wins.
Applies to `/anthropic/v1/*` and Anthropic‑compatible endpoints under `/v1/*`.
```bash
curl -H "x-api-key: $LLMIO_API_KEY" http://localhost:7070/anthropic/v1/models
curl -H "Authorization: Bearer $LLMIO_API_KEY" http://localhost:7070/anthropic/v1/models
```

#### 3. Gemini Native endpoints (x-goog-api-key)
Applies to `/gemini/v1beta/*` endpoints.
```bash
curl -H "x-goog-api-key: $LLMIO_API_KEY" http://localhost:7070/gemini/v1beta/models
```

Point your client at the [trusted gateway URL](wiki/API-Access.md#客户端环境变量) first. Choose the line for your client (only one for Claude Code):

```bash
export OPENAI_API_KEY="$LLMIO_API_KEY"
export ANTHROPIC_API_KEY="$LLMIO_API_KEY"
export ANTHROPIC_AUTH_TOKEN="$LLMIO_API_KEY"
export GEMINI_API_KEY="$LLMIO_API_KEY"
```
> **Note**: `/v1/*` paths are kept for compatibility. Prefer the provider‑specific routes.

## Screenshots

<table>
  <tr>
    <td align="center"><img src="./docs/home.jpeg" alt="Dashboard" /><br/><sub><b>Dashboard</b> — Overview of request volume, token usage and provider metrics</sub></td>
    <td align="center"><img src="./docs/with.jpeg" alt="Associations" /><br/><sub><b>Model Associations</b> — Configure multiple providers per model with weight, capability filters and per-token pricing</sub></td>
  </tr>
  <tr>
    <td align="center"><img src="./docs/log.jpeg" alt="Logs" /><br/><sub><b>Request Logs</b> — Multi-dimensional search and filtering by model, status, TraceID, Session ID and more</sub></td>
    <td align="center"><img src="./docs/chat-io.png" alt="Chat IO" /><br/><sub><b>Session IO</b> — Inspect full request / response, latency breakdown and per-token billing detail for any log entry</sub></td>
  </tr>
</table>

## License

This project is released under the MIT License.

## Star History

[![Stargazers over time](https://starchart.cc/atopos31/llmio.svg?variant=adaptive)](https://starchart.cc/atopos31/llmio)
