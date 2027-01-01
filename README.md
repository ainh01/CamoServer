# Server control plane

Go + PostgreSQL control plane for `profile-manager` runners. It owns the
Google, proxy and Roblox inventory and coordinates Phase 1, Phase 2 and Phase 3
jobs. Runners connect outbound over WebSocket and receive only the inventory
needed for the job they are currently assigned.

The development phase is public and secret-free. Authentication, TLS
termination and credential encryption are deferred; do not expose this API to
an untrusted network.

## Run with Docker Compose

Fresh start (build the server image, start PostgreSQL and the server):

```sh
docker compose up -d --build
```

Rebuild and redeploy only the server against the existing database in one
command (leaves the `camoserver-db-1` container untouched):

```sh
docker rm -f camoserver-server-1 2>/dev/null; docker compose up -d --build --no-deps server
```

The compose project is fixed as `camoserver` so the container, network and
volume names stay stable across checkouts. The server listens on `:3323`
inside the container and Compose publishes host port `3323` (`3323:3323`) for
a local reverse proxy such as Caddy. The development API is unauthenticated;
anyone who reaches it can control the server, so restrict the port with a
firewall or change the mapping to `127.0.0.1:3323:3323` when Caddy runs on the
same host.

```sh
curl http://127.0.0.1:3323/healthz
curl http://127.0.0.1:3323/readyz
```

`/healthz` only checks that the process is alive. `/readyz` also pings
PostgreSQL. Compose keeps two named volumes, `postgres-data` for the database
and `artifact-data` mounted at `/artifacts`.

## HTTPS with Caddy

Caddy obtains and renews the certificate automatically. Add one site block to
the existing Caddyfile, replacing the domain with your own:

```caddyfile
regacc.autos {
    reverse_proxy 127.0.0.1:3323
}
```

Validate and reload Caddy, then check the proxied endpoint:

```sh
caddy validate --config /etc/caddy/Caddyfile
systemctl reload caddy
curl -fsS https://regacc.autos/healthz
```

If Caddy runs in Docker instead of systemd, reload that container:

```sh
docker exec caddy caddy reload --config /etc/caddy/Caddyfile
```

Caddy proxies the Runner WebSocket on the same block. Point the Runner at
`https://regacc.autos`; it connects to `wss://regacc.autos/ws/runner`
automatically. Certificates renew on their own, with no cron job.

The SQL schema lives in `internal/store/migrations/` and is applied
automatically when the server starts. `001_initial.sql` creates the inventory,
job, attempt and event tables. `002_session_retry.sql` replaces the
single-session-per-Google-account constraint with a partial unique index so a
Google account can have one active (`preparing` or `ready`) browser session and
any number of failed historical sessions.

## Browser control panel

Open `http://127.0.0.1:3323/` in a browser. The built-in page is served by the
server binary (plain HTML/CSS/JS embedded in the Go build). It first asks for
the hardcoded UI login (`nhat` / `1234`), then covers the
everyday workflow without using the API directly:

- **Overview** shows inventory counts, connected runners and recent jobs.
- **Jobs** creates batches of combined jobs: **Phase 1 + Phase 2 + harvest**
  (saves consistent accounts), **Phase 1 + Phase 2 + Phase 3 + harvest**
  (default, saves harvested accounts) and **Phase 3 + harvest** (upgrades
  consistent accounts). Enter a count and the server picks the next unused
  accounts and proxies automatically; **Phase 3 + harvest** shows how many
  consistent Roblox accounts are available right now. Phase 3 lets you set the
  birthday; a blank year defaults to 2008 and blank month and day are random.
  The Roblox API request always sends gender 3.
  **Clean done jobs** removes succeeded, failed and canceled job history and
  its logs; active jobs are kept. **Cancel all** cancels every queued, assigned
  and running job; finished jobs are kept.
- **Looping** repeats **Phase 1 + Phase 2 (no harvest)** on a fixed set of
  Google accounts. Choose how many jobs each cycle adds, the runner (Automatic
  or a specific runner) and the interval in minutes (default 30). The loop takes
  that many `available` Google accounts when created and keeps reusing them;
  each cycle adds one normal job per account that has no active job. The same
  cookies and account states are not harvested, and a **Stop** button ends
  future cycles and releases the accounts. Jobs already added keep running.
- **Runners** lists registered runners with live connection, slot, CPU and RAM
  status. **Clear disconnected** removes disconnected runners from the list;
  their job history is kept and a runner reappears when it reconnects.
- **Google accounts** and **Proxies** list inventory, let you enable/disable or
  archive/restore records, and include a bulk box. The Google table loads 100
  rows per page; **Newer** and **Older** follow the server cursor, and the search
  box filters the current page. Its overview, page header and job form show the
  available count from a summary query, not the loaded page, and the Google page
  header shows that count as a large figure. The proxy
  table loads at most 1,000 rows per refresh. The
  Google box adds or updates by email. The proxy box adds every line by default,
  keeping duplicates for rotating endpoints; uncheck **Keep duplicates** to
  update matching scheme/host/port/username rows and add new ones. **Empty
  Google accounts** archives every active Google account so only a newly
  imported batch is used by new jobs, and **Empty proxies** does the same for
  proxies; archived rows stay restorable from **Show archived**. **Load all**
  streams every active row into the box and **Download** saves the same text;
  **Apply** sends the box as one stream and reports applied, invalid and the
  first 100 error lines.
- **Roblox accounts** is an export box, not a per-account table. The selected
  state loads by default. Choose harvested, consistent or all states to load
  those rows, then **Download** the box. Downloading archives the rows it
  streamed, so they leave the export box and appear in the separate **Archived
  accounts** box. The archive box loads only when its button is pressed.
  **Clean Roblox cookies** clears archived cookies and keeps the rows and
  usernames; active accounts are untouched. Use **Import** to add Roblox
  accounts.
- **Runner Phase 3** is a separate app in the same server: its own tables in
  the `phase3` schema, its own `/api/v3` API and WebSocket, and its own tab. It
  queues accounts for the client Phase 3 run on machines behind a VPN. The tab
  shows Queue, Succeeded and Failed counts plus how many Phase 2 consistent
  accounts are in storage. Pick how many accounts to copy, an optional runner
  and **Finish acc**, then **Copy consistent accounts**. Copying removes them
  from consistent at once, success promotes them to harvested, and canceling a
  queued job that never ran deletes it and returns its account to consistent;
  a job that already used an attempt, failed after max attempts, was
  active-canceled, or was deleted leaves the copied account hidden. The jobs list
  shows 100 per page, filters by state and text, paginates, cancels, retries a
  failed job, deletes a finished job, has **Clean done jobs** for all
  succeeded, failed and canceled history, and exports the succeeded accounts
  in the `accounts.txt` format. Downloading marks those jobs downloaded and
  lowers the pending-download target, so the next automation tick may copy
  replacements while consistent accounts remain. The
  **Finish acc** checkbox (off by default) makes the admin runner verify the
  client login, run its local cookie bypass, change the password and fetch the
  real username before reporting the rotated cookie. A normal job succeeds on
  cursor passage and only needs to carry the job cookie; a finish-acc result
  must carry the rotated cookie and a `verified_uid` matching the job cookie's
  account uid. Its runners
  register themselves with their number of worker sessions. The server knows
  nothing about IP addresses; each machine rotates its own VPN. See
  [`docs/phase3.md`](docs/phase3.md).
- **Master Board** shows Mailedu balance, Google mail, Acc Phase 2 and Acc
  phase 3 (succeeded, not yet downloaded) counts, the Phase 3 queue toggle,
  runner lists and the three automation thresholds. Runner rows show only the
  name, a round connected light, ready/maintenance, proxy count and **Edit**,
  sorted connected before disconnected, ready before maintenance, then by name.
  The server evaluates these thresholds every 5 seconds; setting a threshold
  to 0 disables that rule. While Master Board is visible, the browser refreshes
  money every 10s (and re-fetches Google mail if the balance changed), Google
  mail every 5s, and Acc Phase 2 and Acc phase 3 every 2s.
- **Import** remains an add-only JSON path for smaller imports; Roblox import
  can mark rows as harvested or consistent.
- **Download** links to the Runner and Bypass cookie apps and their guides. Each
  row has **Edit links** to change only its download and guide URLs; saved links
  persist on the server. The links open on the hosting sites.

Runner browsers are headless by default; the runner's Headful browser checkbox
opens a visible window for its jobs.

Passwords and cookies are redacted from list and detail APIs. The Google and
proxy bulk boxes and the Roblox export box return them as text. Loading millions
of rows into a browser textarea is limited by browser memory; use **Download**
for a very large export, or download the editable text and edit it outside the
browser.

Section links use URL fragments, so reload, Back and Forward retain the section,
not form contents or search filters. Expand **Quick start** on Overview to read
the introductory instructions. Google overview counts come from the server
summary; other overview counts describe loaded rows (up to 500 jobs and 1,000
Roblox or proxy records). If a refresh fails, the header shows the last
successful update time or indicates that no data loaded.

With Python Playwright and its Chromium browser installed, run
`python tests/test_dashboard.py` from the repository root to check navigation,
refresh feedback and theme contrast against mocked responses. No database is
required.

### Master Board automation

The server evaluates the Master Board settings every 5 seconds, each
rule in its own transaction with its own transaction advisory lock, so repeated
ticks or concurrent server requests cannot duplicate work. Each pass moves
eligible Phase 2 accounts into Phase 3 before calculating the Google and Phase
2 shortfalls, freeing buffer room for replenishment in the same pass:

- `cost_optimized` (default `true`) — ignores `auto_buy_below` and
  `auto_reg_below` and sizes the whole pipeline from `phase3_target` instead.
  Live non-archived harvested accounts, active copied Phase 3 jobs, eligible
  consistent Phase 2 accounts, active jobs that will produce consistent or
  harvested accounts, and unassigned available Google accounts all count toward
  the target. Buying and Phase 2 registration are also bounded by the active
  Phase 3 capacity: the Phase 2 buffer (eligible consistent Phase 2 accounts
  plus queued, assigned and running Phase 2 jobs) never exceeds `2x` the sum of
  worker limits of connected ready Phase 3 runners, while the Phase 3 queue is
  already capped at `3x`, so up to about `5x` capacity waits across the
  pipeline. The server buys only the Google shortfall needed for new Phase 2
  jobs within that buffer (capped at `floor(Mailedu balance / unit price)`) and
  creates only those `phase1_phase2_harvest` jobs, never exceeding the target,
  so a completed target leaves no extra bought Google accounts and no unused
  Phase 2 accounts. Failures are refilled on later ticks instead of being
  covered by a pre-registered buffer. When this is `false`, the two threshold
  rules below apply.
- `auto_buy_below` — when `cost_optimized` is false and available Google
  accounts (`google_accounts` with `state='available'` and
  `deleted_at IS NULL`) are below the threshold, the server buys the shortfall
  from Mailedu using the existing server key and product `2341` (`126 VND`
  each). The purchase quantity is capped at `floor(Mailedu balance / unit
  price)`, so it never buys more than the current balance allows. `0` disables
  this rule.
- `auto_reg_below` — when `cost_optimized` is false and consistent Phase 2
  accounts (`roblox_accounts` with `state='persistent'` and
  `deleted_at IS NULL`) are below the threshold, the server creates
  `phase1_phase2_harvest` jobs for the shortfall, subtracting queued, assigned
  and running jobs that will produce consistent accounts. `0` disables this
  rule.
- `phase3_target` — compares against the same live non-archived harvested count
  shown on the Acc phase 3 card (`roblox_accounts` with `state='harvested' AND
  deleted_at IS NULL`) plus active copied Phase 3 jobs
  (`state IN ('queued','assigned','running') AND roblox_account_id IS NOT NULL`).
  Only when that total is below the threshold does the server copy consistent
  accounts for the shortfall with `max_attempts=200`; if the live harvested count
  already meets or exceeds the threshold, it creates nothing. A failing job is
  retried automatically until attempt 200, then becomes terminally
  failed. Once failed or canceled, jobs are never retried or requeued
  automatically. `0` disables this rule.

The three Master Board bin cards use `h2` headlines (`Google mail`, `Acc Phase
2`, `Acc phase 3`) and show only the bare count. Acc Phase 2 shows live
non-archived consistent accounts (`roblox.persistent`), and Acc phase 3 shows
live non-archived harvested accounts (`roblox.harvested`, `state='harvested'
AND `deleted_at IS NULL`, matching the Roblox accounts Harvested export box),
with **Download** directly below the count and its `Tự reg
ở ngưỡng:` threshold at the bottom. The automation target `phase3_target` uses
that same live non-archived `roblox.harvested` count plus active copied jobs.
Phase 3 runner rows align light, ready/maintenance badge, proxy count and
**Edit** in fixed columns. The summary API still exposes archive-inclusive
counters such as `harvested_total` and `phase2_bin`, but neither the card nor
`phase3_target` uses the whole archive.

When `phase3.queue_state.paused` is true (or that singleton row is missing),
none of the rules acts: no Google profile/buy call, no Phase 2 job and no
Phase 3 job is created. The paused gate is checked inside each rule's
transaction with `FOR SHARE`, so a pause cannot return while an in-flight
automation transaction is still about to create work after the pause commit,
and no rule ever resumes the queue; only an explicit **Resume** changes it.

**Download** (`GET /api/v3/jobs/export`, also triggered by **Download** in the
UI) exports only `succeeded` jobs with `downloaded_at IS NULL`, marks them
downloaded, and archives their harvested rows in one transaction, so they leave
the live harvested bin and are never exported again. Because download archives
the live harvested accounts, it lowers `roblox.harvested`; the next automation
tick copies replacement Phase 3 jobs only if live harvested plus active copied
jobs has fallen below `phase3_target`.

### Phase 3 runner live sync

The Master Board runner editor and the Phase 3 Admin share one revisioned
confirmed configuration per runner (stable runner UUID): display name,
ready/maintenance state, worker limit `1-10` and the ordered proxy list. A
worker limit of `0` is rejected everywhere; maintenance is the explicit stop.
Runtime connection and active-job status are reported separately and never
change the configuration revision.

- `GET /api/v3/runners/{id}/snapshot` returns the confirmed snapshot with
  `config_revision`, `config` (`name`, `state`, `worker_limit`, `proxies`),
  `proxy_sha256`, runtime status and the latest sync operation state.
- `GET /api/v3/events` streams snapshot changes over SSE (`event: snapshot`
  with `{seq, snapshot}`), starting with the current snapshots and sending
  keepalives every 15 seconds.
- Saving the editor sends `POST /api/v3/runners/{id}/config` with
  `{base_revision, origin, name, state, worker_limit, proxies}` (`proxies` is an
  array of lines or a newline-separated string, including `[]` for an empty
  pool). A successful request returns `202` with the pending operation and
  snapshot. The server pushes `runner.config.apply` to a connected Admin that
  advertises the `config_sync` capability after that connection acknowledges
  its snapshot; if the acknowledgement has not arrived yet, the server resends
  `runner.snapshot` and queues the apply until it does. The new revision is
  committed only after the Admin returns `runner.config.apply_ack` with the
  applied proxy hash and count.
- Stale revisions return `409 revision_conflict` with `current_revision` and
  `current_snapshot`. Offline runners, an Admin without `config_sync`, and a
  runner with a pending operation return `409 runner_offline`,
  `admin_upgrade_required` and `operation_pending` respectively.
- A NACK, disconnect, 30-second timeout or server restart fails a pending
  operation while leaving the confirmed snapshot unchanged. Reconnecting
  runners receive the confirmed snapshot in `runner.welcome` and acknowledge it
  with `runner.snapshot_ack`; a queued configuration apply is released after
  that acknowledgement. `runner.ready` never blocks on the acknowledgement, and
  a `runner.config.update` with the current `base_revision` also acknowledges
  the snapshot, allowing an Admin to save immediately after reconnecting;
  stale revisions are still rejected. Proxy hashing uses the trimmed ordered
  non-empty LF lines plus a trailing newline, so an empty pool is valid and
  converges to `proxies: []`.
- The saved name is authoritative: a reconnect keeps the confirmed name unless
  `runner.hello` explicitly sends `name_changed: true`; `runner.welcome`
  returns the snapshot and stored name. The legacy `PUT /api/v3/runners/{id}`
  remains an atomic direct edit. Legacy Admins without `config_sync` continue
  to connect and run jobs.
- **Backup proxy** and **Load proxy** on the Master Board Phase 3 runner card
  and Phase 3 tab Runners card provide exactly five fixed slots with no
  add/remove controls. Saving records
  the current proxy lists of connected Phase 3 runners only, never Phase 2 or
  aggregate proxies. Loading restores the saved proxies to matching online
  Phase 3 runners through the revisioned config sync (or a direct edit for a
  legacy Admin without `config_sync`) and leaves offline runners untouched.
  `GET /api/v3/runner-proxy-slots` lists the slots (with `saved_at`,
  `runner_count` and `proxy_count`), `PUT /api/v3/runner-proxy-slots/{slot}`
  saves slot `1-5`, and `POST /api/v3/runner-proxy-slots/{slot}/load` restores
  one slot. **Split proxy** takes a pasted proxy list, shuffles it, divides it
  evenly across connected Phase 3 runners and overwrites their old proxies;
  `POST /api/v3/runner-proxies/split` performs the split.

The live-sync tables and `config_revision` are added by migration
`021_phase3_runner_config_sync.sql` (additive only). The five fixed proxy
backup slots are added by `027_phase3_runner_proxy_slots.sql`. Cleanup indexes
for terminal jobs and artifacts are added by `028_clean_done_indexes.sql`;
`029_job_events_attempt_index.sql` indexes the `job_events.attempt_id` foreign
key so deleting job attempts does not rescan the full events table per attempt.
`030_phase3_default_attempts_50.sql` raises the Phase 3 default retry limit to 50
for new and active jobs, and `031_phase3_default_attempts_200.sql` raises it to
200 and widens the allowed range to 1-200.

## API

All endpoints are under `/api/v1` except the WebSocket route, health checks and
Runner Phase 3 (`/api/v3`, documented in [`docs/phase3.md`](docs/phase3.md)).
List endpoints accept `limit` (1-1000, default 100) and `offset`. Inventory list
endpoints accept `include_archived=true`. JSON requests must contain exactly one
JSON document. Unexpected errors handled by the HTTP store error mapper return a
generic `internal_error`, not the database error text.

Single-record inventory GET and successful PATCH responses include an `ETag`.
Send that value unchanged in `If-Match` on PATCH to protect edits made from an
older view. An outdated token returns 412. A concurrent change during the
server's read/write window returns 409 even without a token. Reload the record
and review the changes before resubmitting. Without `If-Match`, changes made
before the server reads the record are not detected. Migration 003 advances
`updated_at` on every inventory update, including archive and restore.

### Inventory

Proxies:

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/v1/proxies` | Create a proxy |
| `GET` | `/api/v1/proxies` | List proxies (passwords redacted) |
| `GET` | `/api/v1/proxies/{id}` | Get one proxy |
| `PATCH` | `/api/v1/proxies/{id}` | Update scheme, host, port, credentials or `enabled` |
| `DELETE` | `/api/v1/proxies/{id}` | Archive the proxy |
| `POST` | `/api/v1/proxies/{id}/restore` | Restore an archived proxy |
| `POST` | `/api/v1/proxies/import` | Add-only bulk import from text |
| `POST` | `/api/v1/proxies/empty` | Archive every active proxy; returns the archived count |
| `GET` | `/api/v1/proxies/bulk` | Download every non-archived proxy as editable text |
| `POST` | `/api/v1/proxies/bulk` | Add every row by default, keeping duplicates; `mode=upsert` updates by scheme/host/port/username |

Google accounts:

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/v1/google-accounts` | Create a Google account |
| `GET` | `/api/v1/google-accounts` | List Google accounts (passwords redacted); `limit` defaults to 100, `before` continues from `next_cursor` |
| `GET` | `/api/v1/google-accounts/summary` | Active total, available and Phase 1 ready counts |
| `GET` | `/api/v1/google-accounts/{id}` | Get one Google account |
| `PATCH` | `/api/v1/google-accounts/{id}` | Update fields; manual state changes are limited to `available` and `disabled` |
| `DELETE` | `/api/v1/google-accounts/{id}` | Archive the Google account |
| `POST` | `/api/v1/google-accounts/{id}/restore` | Restore an archived account |
| `POST` | `/api/v1/google-accounts/import` | Add-only bulk import from text |
| `POST` | `/api/v1/google-accounts/empty` | Archive every active Google account; returns the archived count |
| `GET` | `/api/v1/google-accounts/bulk` | Download every non-archived Google account as editable text |
| `POST` | `/api/v1/google-accounts/bulk` | Add or update by email from `text/plain` |

Roblox accounts:

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/v1/roblox-accounts` | Create a persistent or harvested account |
| `GET` | `/api/v1/roblox-accounts` | List accounts; optional `state=persistent` or `state=harvested` (cookies and passwords redacted) |
| `GET` | `/api/v1/roblox-accounts/summary` | Active total, consistent, harvested and available counts; `harvested_total` counts all harvested rows including archived/downloaded rows; available means consistent accounts without an active Phase 3 + harvest job |
| `GET` | `/api/v1/roblox-accounts/{id}` | Get one account |
| `PATCH` | `/api/v1/roblox-accounts/{id}` | Update username, password or cookie; changing `state` is rejected |
| `DELETE` | `/api/v1/roblox-accounts/{id}` | Archive the account |
| `POST` | `/api/v1/roblox-accounts/{id}/restore` | Restore an archived account |
| `POST` | `/api/v1/roblox-accounts/clean-cookies` | Clear cookies, passwords and harvest text on archived accounts only; rows and usernames stay |
| `POST` | `/api/v1/roblox-accounts/import` | Add-only bulk import of `username:password:<cookie>` rows as harvested or consistent (`state`) |
| `GET` | `/api/v1/roblox-accounts/bulk` | Stream Roblox accounts with a username; optional `state=persistent` or `state=harvested`; `archive=true` streams active rows then archives exactly those rows, and `archived=true` streams archived rows instead |
| `POST` | `/api/v1/roblox-accounts/bulk` | Add or update by username from `text/plain`; `state` selects the state of new rows |
| `GET` | `/api/v1/roblox-accounts/export` | Download non-archived rows as `accounts.txt`; optional `state=harvested` (default) or `state=persistent` |

Archive is a soft delete: the row stays in PostgreSQL with `deleted_at` set,
and default inventory lists exclude archived rows. Archiving does not revoke
previously queued work. There is no hard-delete endpoint or edit history.
**Clean Roblox cookies** keeps archived rows and usernames but empties their
cookies, passwords and harvest text; active accounts are untouched.

Add-only import formats (`POST .../import`):

- Google: `email|password|login URL`, at most 10,000 rows per request.
  Duplicate normalized emails are reported as `duplicates`.
- Proxies: one per line, at most 100,000 rows per request. Accepted forms are
  `host:port`, `host:port:user:pass`, `user:pass@host:port` and
  `http://...` / `socks5://...` URLs. `default_scheme` defaults to `http`.
- Roblox: `username:password:<cookie>`, at most 100,000 rows per request.
  `state` selects `harvested` (default) or `persistent` (shown as "consistent"
  in the UI).

Bulk editing formats (`POST .../bulk`, `GET .../bulk`):

- Google: `email|password|login URL`, one row per line. A previously unseen,
  non-archived email becomes an available account. An existing active email
  updates password and login URL while keeping its state, runner assignment and
  session assignment.
- Proxies: the same syntax as import. Every valid line is added as a new enabled
  proxy by default, including duplicates, which fits rotating endpoints. With
  `mode=upsert`, a previously unseen address is added enabled and an existing
  active scheme/host/port/username updates its password while keeping its
  enabled state.
- Roblox: `username:password:<cookie>`, one row per line. A previously unseen
  username uses the `state` query value, default `harvested`. An existing
  active username updates its cookie and keeps its state; a harvested row also
  rewrites its harvest text.
- `GET` streams every non-archived row as `text/plain`; Roblox accepts
  `state=persistent` or `state=harvested` to filter and streams both states when
  omitted. With `archive=true`, Roblox streams the active rows and then archives
  exactly the rows it streamed, after the stream succeeds. With `archived=true`
  it streams archived rows instead; the two flags cannot be combined. `POST`
  accepts a streaming `text/plain` body with no row limit and
  returns
  `{"applied":N,"invalid":M,"errors":[{"line":L,"message":"..."}]}`. Invalid
  rows are skipped and reported with their line number; batches of 5,000 valid
  rows are applied as the stream is read.
- Natural-key matching never touches archived rows. Lines removed from the box
  do not delete or archive records; the box only adds and updates. Record IDs
  are never required or sent.

### Runners

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/runners` | List runners not hidden by **Clear disconnected** |
| `POST` | `/api/v1/runners/clear-disconnected` | Hide disconnected runners from the list |

A hidden runner reappears when it registers again. Its runner record and job
history are kept.

### Download links

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/download-links` | List the Runner and Bypass cookie download rows |
| `PUT` | `/api/v1/download-links/{slot}` | Replace the download and guide URLs for `runner` or `bypass` |

Both URLs must be nonempty `http` or `https` URLs. The row names and the two
slots are fixed; only the download and guide URLs can change.

### Jobs

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/v1/jobs` | Create one or a batch of queued jobs |
| `GET` | `/api/v1/jobs` | List jobs, newest first |
| `GET` | `/api/v1/jobs/{id}` | Job detail |
| `POST` | `/api/v1/jobs/{id}/cancel` | Cancel a queued, assigned or running job |
| `GET` | `/api/v1/jobs/{id}/events` | Recorded runner events for the job |
| `POST` | `/api/v1/jobs/clean-done` | Delete succeeded, failed and canceled jobs, attempts, events and artifacts |
| `POST` | `/api/v1/jobs/cancel-all` | Cancel all queued, assigned and running jobs |

HTTP job creation, list and detail responses omit payloads and results but keep
the error code and message so a failed job explains itself. Event responses keep
IDs, timestamps, standard levels (`debug`, `info`, `warn`, `error`; other levels
become `unknown`), phase, message and data. **Clean done jobs** deletes terminal
job history, its attempts, events and artifacts in committed batches, and
clears Roblox account links to those jobs; queued, assigned and running jobs
are kept.

Create a job or batch with:

```json
{
  "type": "phase1_phase2_phase3_harvest",
  "count": 100,
  "requested_runner_id": "00000000-0000-0000-0000-000000000000",
  "payload": {}
}
```

`count` defaults to 1 and accepts at most 100,000 per request. The response is
`{"requested": N, "created": M, "job_ids": [...]}`. For the combined types and
`phase3_harvest` the server picks the next unused accounts in one transaction
(`available` Google accounts, or `persistent` Roblox accounts for
`phase3_harvest`) and the next enabled proxy for each job. When fewer accounts
are available than requested, jobs are created for the available ones and
`created` is smaller than `requested`. An explicit account id is only accepted
with `count` 1.

Supported types:

- `phase1_phase2`: Phase 1 + Phase 2 in one browser with no harvest. Only the
  Looping scheduler creates this type. The result needs no cookie or username
  and leaves the loop's Google account in the `looping` state.
- `phase1_phase2_harvest`: Phase 1 + Phase 2 in one browser; saves a consistent
  (`persistent`) Roblox account.
- `phase1_phase2_phase3_harvest`: Phase 1 + Phase 2 + Phase 3 + harvest in one
  browser; saves a harvested Roblox account. This is the default in the web UI.
- `phase3_harvest`: upgrades a consistent Roblox account to harvested; `count`
  picks the next consistent accounts. The runner receives that account's Phase 2
  `.ROBLOSECURITY` cookie and does not run the Google link flow.
  `roblox_account_id` is optional with `count` 1.
- `phase1` requires `google_account_id`. The account must be `available`. The
  proxy is selected when the job is created. `requested_runner_id` is optional;
  when omitted, a Google account `assigned_runner_id` is used if present.
- `phase2` and `phase2_phase3_harvest` require `google_account_id` in
  `phase1_ready` state with a ready browser session. They always run on the
  runner that owns that session and reuse its proxy and `workspace_ref`.

The legacy single-step types remain available for existing data and API
clients; the Jobs tab exposes only the three combined types above, while
`phase1_phase2` is created from the Looping tab.

A Google or Roblox account cannot have two active jobs of the same ownership
scope at once. Only one active job per account is allowed for the account's
job types.

### Looping

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/v1/loops` | Start a loop |
| `GET` | `/api/v1/loops` | List loops, newest first |
| `POST` | `/api/v1/loops/{id}/stop` | Stop future cycles and release the loop's accounts |

Create a loop with:

```json
{
  "job_count": 10,
  "interval_minutes": 30,
  "requested_runner_id": "00000000-0000-0000-0000-000000000000"
}
```

`interval_minutes` defaults to 30 and accepts 1 to 10,080. A new loop schedules
its first cycle immediately, then adds another batch every
`interval_minutes`. It takes exactly
`job_count` currently available Google accounts (with no active job) and moves
them to the `looping` state. Those accounts are reserved for that loop and do
not appear as available to normal batches. Every cycle adds `phase1_phase2`
jobs for the bound accounts that have no active job, using the same runner
choice and rotating proxies as normal jobs. The cycle interval is measured from
the scheduled time; cycles missed during an outage are skipped rather than
replayed in a burst. Stopping a loop deletes its account bindings, returns them
to `available`, and leaves jobs already created in the queue. A loop that has
no eligible accounts or no proxy keeps its next cycle pending until the next
scheduler pass.

The scheduler checks for due loops every 15 seconds. A loop's `next_run_at` and
`last_run_at` are shown in the UI. `phase1_phase2` is accepted by the runner
protocol but cannot be created through `POST /api/v1/jobs`; only the loop
scheduler creates it. Connected runners need a build that supports
`phase1_phase2`; an older runner rejects the job as an unsupported type.

### Proxy rotation

There are no health checks, latency scores or fixed proxy-to-profile bindings.
Every new Phase 1 or Phase 3 job takes the next enabled, non-archived proxy in
`id` order, keyed by the persisted `proxy_rotation_state.last_id` and wrapping
to the first enabled proxy at the end. The selected proxy is stored on the job
and reused by every attempt of that job and by the browser session created for
it. Archived or disabled proxies are skipped. Phase 2 reuses the session proxy
and never rotates mid-session.

### Account state rules

Google account states: `available`, `reserved`, `phase1_ready`, `used`,
`disabled`, `looping`. Phase 1 moves an account from `available` to `reserved`
when the job is leased, and to `phase1_ready` when the runner reports success.
Phase 2 marks it `used` after a successful OAuth result. The Looping scheduler
moves bound accounts to `looping` and returns them to `available` when the loop
stops. Operators can only toggle accounts between `available` and `disabled`;
job-managed and loop-managed states are rejected by PATCH.

Roblox account states: `persistent` (shown as "consistent" in the UI) and
`harvested`. `phase1_phase2_harvest` and Phase 2 create a persistent account.
`phase1_phase2_phase3_harvest`, `phase2_phase3_harvest` and `phase3_harvest`
results are the only paths that change an account to `harvested`. The
transition is one-way: PATCH cannot change state, and the store preserves
`harvested` even if an update carries another value.

Duplicate result delivery is idempotent. A duplicate completion for an attempt
whose result was already applied does not insert a second Roblox account, does
not duplicate harvest text, and does not release runner slots twice. A late
result for an attempt that was already removed is acknowledged without an
error, so the runner discards its stored copy instead of retrying it.

### Runner assignment and leases

Manual assignment uses `requested_runner_id` on job creation. A job with a
requested runner is only offered to that runner. Phase 2 jobs always request
the runner that owns the browser session. When a runner disconnects, is reset
on server start, or the reaper finds a queued job still pinned to a
disconnected runner, the server clears `requested_runner_id` so the job returns
to the shared queue instead of staying stranded. Automatic jobs are shared
evenly: a runner that is ahead of the least-loaded connected runner with free
capacity does not lease another automatic job, so runners keep similar active
loads.

A runner leases work only after it has registered and is connected, while
`active_slots < slot_limit`. When a runner asks for work and receives
`runner.idle`, the server remembers that outstanding request and checks it
every 500 ms; a newly queued job is then sent immediately as `job.assign`
without waiting for another `runner.ready`. Each idle request receives at most
one job, so runners still control how much work they accept. A runner reports
its configured maximum concurrent jobs (default 50, adjustable up to 1000) and
paces itself by live CPU and RAM, so every connected runner is eligible for
every job type; the old `headful` / `virtual_display` capability gating was
removed. Runner browsers are headless by default; the runner's Headful checkbox
opens the window when selected. With the runner's default persistent browser
mode, one browser process serves the self-contained job types (`phase3_harvest`
and the combined Phase 1/2/3 types) and each job gets a fresh context with its
own proxy and no cookies from earlier jobs. The `phase1`, `phase2` and
`phase2_phase3_harvest` types keep a per-job browser because they carry a Google
session from Phase 1 to Phase 2.

Leases last two minutes and are extended by heartbeats. The background reaper
requeues expired attempts up to three attempts, releases the runner slot, and
resets an uncommitted Phase 1 reservation. Attempts carry a server-generated
`attempt_id`; results and events for an expired or superseded attempt are
ignored, so a late runner cannot overwrite a newer attempt. Canceling a queued
job finalizes it immediately. Canceling an active job also finalizes it
immediately, releases its runner slot and Phase 1 reservation, and sends
`job.cancel` to the assigned runner. The server ignores any result that runner
reports later, so cancellation still works when the runner is slow, frozen or
disconnected.

## Runner WebSocket protocol

Connect to either route with the runner UUID:

```
ws://127.0.0.1:3323/ws/runner?runner_id=<uuid>
ws://127.0.0.1:3323/api/v1/ws/runner?runner_id=<uuid>
```

Messages are JSON envelopes. `protocol` must be `1`, `type` selects the
message, `message_id` correlates replies, and `payload` is a JSON object.
`job_id` and `attempt_id` are UUIDs; they are the zero UUID when a message is
not associated with a job or attempt. The server never sends inventory except
inside a `job.assign` payload for the job being leased.

Runner-to-server messages:

| Type | Payload | Effect |
|---|---|---|
| `runner.hello` | `name`, `os`, `app_version`, `slot_limit`, `capabilities`, optional `name_changed` | Registers or updates the runner; the saved name is kept unless `name_changed` is true; server replies `runner.welcome` with the stored `name` |
| `runner.ready` | none | Requests work; server replies `job.assign` or `runner.idle`; after an idle reply, new work may arrive asynchronously as `job.assign` |
| `runner.heartbeat` | `cpu_percent`, `memory_percent` | Updates runner usage and extends the active lease; replies `runner.heartbeat_ack` |
| `job.ack` | none | Moves an assigned attempt to `running` |
| `job.event` / `job.progress` | `level`, `phase`, `message`, `data` | Stores a job event; signup CAPTCHA and dirty-proxy errors are prefixed with the runner name |
| `job.result` | `outcome`, plus job-type fields | Finalizes the attempt; replies `job.ack_result` |

`job.result` outcomes are `succeeded`, `failed` and `canceled`. Success fields
by job type:

- `phase1`: `workspace_ref` (required).
- `phase1_phase2`: no required fields; the server records the result without
  storing a Roblox account or cookie.
- `phase2`: `roblox_cookie` (required); optional `username`.
- `phase2_phase3_harvest`: `roblox_cookie`, `username` and `password` (all
  required); the server writes `username:password:<cookie>` as `harvest_text`
  and records the job as both the Phase 2 and Phase 3 reference.
- `phase1_phase2_harvest`: `roblox_cookie` and `username` (both required); the
  server saves a `persistent` Roblox account for the Google account and marks
  the Google account `used`.
- `phase1_phase2_phase3_harvest`: `roblox_cookie`, `username` and `password`
  (all required); the server saves a `harvested` account with the job as both
  the Phase 2 and Phase 3 reference and marks the Google account `used`.
- `phase3_harvest`: `username`, `password` and `roblox_cookie` (all required);
  the server writes `username:password:<cookie>` as `harvest_text`.

The runner reports the username and password that Phase 3 generated. For a
Phase 2 result without Phase 3, it looks up the signed-in username through the
authenticated-user endpoint; that lookup is never cached. For
`phase1_phase2_harvest`, which carries only the cookie, the runner reports the
fixed placeholder username `username` and password `password` and skips that
lookup. The server requires a nonempty `username` on harvest results and a
nonempty `password` whenever the result becomes a harvested account.

Server-to-runner messages: `runner.welcome`, `runner.idle`, `job.assign`,
`runner.heartbeat_ack`, `job.ack_result`, `job.cancel` and `error`.

`job.assign` payload shape:

```json
{
  "job": { "id": "...", "type": "phase1", "payload": {} },
  "work": {
    "proxy": { "scheme": "http", "host": "proxy.test", "port": 8080 },
    "google_account": { "email": "person@example.test", "login_url": "https://example.test/login" }
  }
}
```

`work` contains the job's own `payload` fields plus the job-scoped inventory
for its type: `google_account` and `proxy` for Phase 1 and the two combined
Phase 1 types, `workspace_ref` and `proxy` for Phase 2, and `roblox_account`
and `proxy` for Phase 3.

## Development and tests

Tests that need PostgreSQL require `TEST_DATABASE_URL` naming a disposable
database. Each test creates and drops its own schema, so tests can run in
parallel against one database. The Docker build compiles the server; it does
not run tests. Run the database-free tests separately:

```sh
docker run --rm -v "$PWD:/src" -w /src golang:1.24-alpine \
  sh -c 'go vet ./... && go test ./internal/domain ./internal/runnerhub'
```

For the database and end-to-end suites, start a disposable PostgreSQL and run:

```sh
docker run --rm --network camoucat-server-test-net \
  -e TEST_DATABASE_URL='postgres://camoucat:camoucat@camoucat-server-test-db:5432/camoucat_test?sslmode=disable' \
  -v "$PWD:/src" -w /src golang:1.24-alpine \
  go test ./... -v
```

The suite covers parser edge cases, archive/restore with no row removal,
round-robin proxy rotation, natural-key bulk edits, clear-disconnected
runners, duplicate-job rejection, Phase 1/2/3 lifecycle, combined harvest
references, one-way state transitions, idempotent duplicate results, lease
expiry and stale-attempt fencing, manual runner assignment, and an end-to-end
HTTP + WebSocket Phase 1 then Phase 2 flow.

`Store.Open` uses the Compose database DSN
(`postgres://camoucat:camoucat@db:5432/camoucat?sslmode=disable`). `OpenDSN` is
available for non-Compose deployments and tests.

## Current limits and handoff

The server foundation is complete and tested. The following work remains for a
continuation coding model:

- The runner client and job executor live in `profile-manager` (`camoucat-runner.exe`
  and `--runner`); browser launches from Runner mode are headless unless the
  Headful browser checkbox is selected.
- Add artifact upload/download handlers and runner-side artifact transfer. The
  `artifacts` table and `/artifacts` volume exist, but no artifact HTTP route is
  implemented yet.
- On runner reconnect, in-flight jobs currently wait for the two-minute lease
  to expire and be requeued; add immediate lease recovery if faster failover is
  required.
