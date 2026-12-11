# Homelab alerts

The homelab module is the first slice of moving the Python alert pipeline (the `hl-webhook-services` receiver writing `dita.db`) into Camelot. It keeps an honest ledger of homelab incidents, receives signed webhooks, and shows the incidents and container updates on the board. In this slice it only **reads** `dita.db`. It never writes to it.

## What the module owns

| Package | Role |
|---|---|
| `internal/alertmodel` | `Alert`, `Event`, `Update`, `Service`, the request and response types, the errors (`ErrNotFound`, `ErrInvalid`, `ErrActiveKey`, `ErrStale`, `ErrReadOnly`) |
| `internal/alertrepository` | the `Repository` interface, the `sqlite/` implementation and its migrations (set `alert`), and `ditadb/`, the read-only reader of `dita.db` |
| `internal/alertservice` | the ledger's rules (below) and the import |
| `internal/webhookhandler` | `POST /webhooks/{route}` on its own loopback listener |
| `internal/jobshandler` | the JSON endpoints on the web server |
| `src/app/homelab.templ`, `updates.templ` | the board pages `/homelab` and `/homelab/updates` |
| `cmd/homelab_cmd.go` | `camelot homelab alerts \| updates \| resolve \| age-out \| import` |
| `mcphandler` | the tools `homelab.alerts.list` and `homelab.alerts.resolve` |

The tables live in Camelot's own database (`<vault>/.camelot/camelot.db`, ADR-001), so the one-kernel rule (ADR-003) covers them too:

- `alerts`: one row per incident. A repeat increments `count` and `last_seen` on that row. **`dedupe_key` is unique among active rows** (status `open` or `acked`), enforced by a partial unique index and checked in the write transaction; closed rows keep their key as history.
- `alert_events`: the append-only transitions `opened`, `incremented`, `resolved` and `aged_out`, with time, actor and note. Each one commits in the same transaction as the row change it records (AGENTS.md rule 3). A write based on a stale read (the row's `updated_at` changed) is refused and retried.
- `container_updates` and `homelab_services`: mirrors of `dita.db`, upserted by container and by name.

### The ledger's rules (`alertservice`)

- **`OpenOrIncrement`**: a report whose dedupe key has an active row increments that row. If the key's newest row was closed *here* (by a webhook, the CLI, the API or MCP) less than the dedupe window ago (default 600 s), the report reopens that row: the event is `opened`, noted "reopened". Any other report opens a new row. Severity is `critical`, `warning` or `info` (default `warning`). Source, dedupe key and title are required and must be one line each.
- **`Resolve`**: closes the active row of a dedupe key, or the active row with an ID (one of the two). **`ResolveAll`**: closes every active row of a source.
- **`AgeOut(days)`**: closes as `aged_out` every active row whose `last_seen` is more than `days` days old. Other rows are left alone.
- **`Summary`**: counts every alert by status and the active ones by source, each with its formula (AGENTS.md rule 4).

## HTTP surface

| Listener | Method and path | Answer |
|---|---|---|
| receiver (`--homelab-listen`, default `127.0.0.1:8644`) | `POST /webhooks/{route}` | `202 {"status","alert_id"}`. `status` is `opened`, `incremented`, `reopened`, `resolved` or `no_open_alert`. 401 on a signature failure, 400 on a malformed JSON body or one the ledger refuses, 404 on an unknown route |
| web server (`--listen`) | `GET /api/homelab/alerts?status=&source=&limit=` | `200 {"alerts":[…],"limit":n}`, newest `last_seen` first. `limit` defaults to 100 and is at most 1000 |
| web server | `GET /api/homelab/updates` | `200 {"updates":[…]}` |
| web server | `POST /api/homelab/alerts/resolve` with `{"dedupe_key"}` or `{"id"}`, optional `"actor"` (default `api`) | `200 {"closed":[…]}`. 404 when nothing active matches, 400 on a bad body |
| web server | `GET /homelab`, `GET /homelab?status=…`, `GET /homelab/updates` | HTML pages: the summary header, the active alerts as cards, the updates table |

The receiver's body is one condition:

```json
{"source": "uptime-kuma", "service": "jellyfin", "severity": "critical", "title": "Jellyfin is down",
 "message": "HTTP 502", "dedupe_key": "kuma:jellyfin", "status": "firing"}
```

`source` defaults to the route's name and `status` defaults to `firing`. `resolved` closes the key's active row. Unknown fields are ignored.

## Signature (V2)

- `X-Webhook-Timestamp`: the delivery time in Unix seconds, as a decimal integer.
- `X-Webhook-Signature-V2` (or the route's configured header): **bare lowercase hex** of `HMAC-SHA256(secret, "<timestamp>" + "." + raw_body)`.
- Refused with 401: a missing signature or timestamp, a timestamp more than 300 s from the receiver's clock in either direction, a non-integer timestamp, uppercase hex, and a delivery signed only with the legacy `X-Webhook-Signature` (V1: body-only, replayable). The V1 header can't be configured as a route's header.
- The MAC is compared with `hmac.Equal`. The MAC, the timestamp parse and the window check are all computed before one combined decision, so the time taken does not reveal which check failed.
- Each route's secret comes from the environment variable its config names (`secret_env`). The config holds only the variable's name. `serve` refuses to start if a route has no `secret_env` or if the variable is unset or empty. The secret is never logged.

The same scheme as the Hermes gateway's generic V2 webhook. A shell sender:

```sh
ts=$(date +%s)
sig=$(printf '%s.%s' "$ts" "$body" | openssl dgst -sha256 -hmac "$SECRET" -r | cut -d' ' -f1)
curl -H "X-Webhook-Timestamp: $ts" -H "X-Webhook-Signature-V2: $sig" -d "$body" http://127.0.0.1:8644/webhooks/kuma
```

## Configuration

Every flag can also be set as `CAMELOT_<NAME>`:

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `--homelab-enabled` | `CAMELOT_HOMELAB_ENABLED` | false | `serve` also starts the receiver |
| `--homelab-listen` | `CAMELOT_HOMELAB_LISTEN` | `127.0.0.1:8644` | the receiver's address, loopback only unless `--behind-proxy` |
| `--homelab-db` | `CAMELOT_HOMELAB_DB` | — | `dita.db`, the default source of `homelab import` (read only) |
| `--homelab-dedupe-window-s` | `CAMELOT_HOMELAB_DEDUPE_WINDOW_S` | 600 | seconds after a close in which a repeat reopens the row |
| `--homelab-routes` | `CAMELOT_HOMELAB_ROUTES` | — | comma-separated `path:SECRET_ENV[:header]`; the header defaults to `X-Webhook-Signature-V2` |

Example: `CAMELOT_HOMELAB_ROUTES=kuma:HL_KUMA_SECRET,beszel:HL_BESZEL_SECRET`, with `HL_KUMA_SECRET` and `HL_BESZEL_SECRET` set in the environment.

## `dita.db` → module tables

`camelot homelab import [--dita-db <path>]` opens `dita.db` with `mode=ro` and `query_only`, and refuses Camelot's own database. It reads all three tables in one read transaction, prints what it inserted, updated, left unchanged and skipped, and can be run again: a second run against an unchanged source changes nothing.

| `dita.db` | Module | Notes |
|---|---|---|
| `alerts.id` | `alerts.origin_id` (unique) | the import's identity: a re-run updates the row it made |
| `alerts.source, service, severity, title, message, dedupe_key, count, reported` | same columns | NULL → empty; `count` at least 1 |
| `alerts.first_seen`, `last_seen` (REAL, Unix seconds) | `first_seen`, `last_seen` (UTC timestamps, µs) | |
| `alerts.status` `open` / `acked` / `resolved` | same | any other status is skipped and named in the output |
| — | `alert_events` | a new row gets `opened` at `first_seen`. A later change gets `incremented` (count grew), `resolved` (closed in `dita.db`) or `opened` (reopened there), by actor `dita.db import`. The time of an imported close is unknown, so its event carries the import time with that note, and it never triggers the dedupe-window reopen |
| `container_updates.container, image, running_version, latest_version, status, compose_dir, applied_at` | same columns | `service` → `service_name`; `running_id`, `latest_id`, `source`, `note`, `first_seen`, `last_seen` are not mirrored |
| `services.name, url, status, last_check` | `homelab_services.name, url, health, checked_at` | `kind`, `container`, `note` are not mirrored |
| `webhook_events`, `cron_runs`, `items`, `media_*` | — | not this module |

An imported alert whose dedupe key already has an active row received here is skipped and named, never merged.

`dita.db` is in WAL mode. A read-only SQLite connection to a WAL database creates `dita.db-shm` and an empty `dita.db-wal` beside it when they are absent. These are SQLite's coordination files. The database's pages are never written.

## Phased plan

1. **Mirror** (this slice). The Python receiver stays the writer. `camelot homelab import` copies `dita.db` into the ledger on demand; the board, the JSON API, the CLI and MCP read the ledger.
2. **Receiver.** Run `serve --homelab-enabled` with one route per sender. Point one low-stakes sender (a test route) at `127.0.0.1:8644` in parallel with Python, and compare the two ledgers. Imports keep mirroring the rest.
3. **Switch writes.** Move every sender to Camelot's receiver, re-signed with V2. Run a final import, then stop importing. Camelot becomes the ledger of record; `AgeOut` runs on a schedule.
4. **Retire the Python receiver.** Stop `hl-webhook-services`' receiver and keep `dita.db` read-only as an archive. Chat fan-out moves behind an interface in Camelot.

### Deliberately not in this slice

- No Telegram or chat sending, no fan-out, no retry queue. `reported` is copied from `dita.db`, and nothing here sets it.
- No writes to `dita.db` and no change to `hl-webhook-services`.
- No Docker, compose, Caddy or systemd wiring: the receiver is not published, and `deployment/` is unchanged. In the stack, the receiver would need `--behind-proxy` and a published port, which is a later decision.
- No scheduled import or age-out: both are CLI commands (`homelab import`, `homelab age-out --days N`).
- No per-sender payload adapters (Uptime Kuma, Beszel, Arcane formats). Senders post the normalised body above.
- No replay guard beyond the 300 s window. A replay inside the window counts as a repeat: it increments the count and opens no new row.
- No acknowledge action (`acked` exists only through the import) and no resolve button on the page. Resolving goes through the CLI, the API or MCP.
- The feed and live refresh (`live.js`) do not watch the ledger yet.
