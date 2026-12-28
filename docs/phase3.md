# Runner Phase 3

Status: server side implemented; the machine's Rust runner handler is not
written yet. This is the whole contract for the server side and for the
machine that connects to it.

## 1. What it is

The same Phase 3 as the browser one in the main app, run in the Roblox client
on a machine that connects through a VPN instead of a proxy. It is a separate
app inside the server binary: its own schema, its own API and WebSocket
endpoint, its own tab. The main app does not know it exists. The only writes to
the main tables are the account lifecycle of a copied consistent account:
copying archives the source row, a successful job turns it into a harvested
account, canceling a queued job that never ran deletes it and restores the
consistent row, and an attempted job that is canceled, fails after max
attempts, or is deleted leaves it archived. No main-app
job rows are created or changed.

The server knows nothing about IP addresses. The machine rotates its VPN by
itself after a number of successes configured on that machine; the server
neither counts nor gates anything per IP.

## 2. The flow

1. An account with a cookie enters Phase 3 as a job (section 5).
2. A machine (one Phase 3 runner per PC) asks for work. The server hands it
   one job per free worker session, first in, first out.
3. The machine puts the account into its local cookie pool. A worker session
   completes it in the Roblox client.
4. The machine reports the result: `succeeded` with the username, password,
   the job's cookie and the uid the worker proved it logged in as, or `failed`
   with a reason. The server rejects a success whose cookie or uid does not
   match the job; a failed job goes back to the queue for its next attempt when max_attempts allows it (default 1, so no retry), as
   in the main app.
5. After the number of successes set on the machine (25 by default; Roblox
   allows 29 per IP), the machine changes its VPN IP itself and continues.

## 3. Tab "Runner Phase 3"

One more button in the tab bar, one page, one script file. The page has:

- **Summary:** Queue (queued, assigned and running), Succeeded and Failed.
  The create card also shows how many Phase 2 consistent accounts are in
  storage.
- **Create a job:** pick the number of accounts, an optional runner and the
  **Finish acc** checkbox (off by default). **Copy consistent accounts** sends
  the copy request with retries fixed at 3; when Finish acc is on, the job
  carries `finish_acc: true` so the runner runs its local cookie bypass after
  the worker checks the account and reports success only if that bypass
  succeeds (with the new cookie). The HTTP endpoint still accepts bulk
  `username:password:cookie` lines (up to 100,000 per request) for scripts.
- **Copy consistent accounts from main:** reads `roblox_accounts` rows with
  state `persistent` (the main app's "consistent" accounts: Phase 1 and
  Phase 2 finished, a cookie, no Phase 3 yet), creates one job per account not
  copied yet and archives the source row in the same transaction, so the
  account disappears from consistent immediately and cannot be copied or run
  twice. A successful job turns that row into `harvested` with the new
  username, password and cookie. Canceling a queued job that never ran deletes
  the job and makes the copied row consistent again so the account is not
  wasted; canceling a requeued job that already used an attempt leaves its row
  archived. A failed (including after max attempts), active-canceled or
  deleted job leaves it archived and never returns it to consistent. Startup migration `010_phase3_consume.sql` heals rows
  copied by older servers (succeeded jobs become harvested, the rest archived).
- **All jobs:** username, state, runner, attempt, error, created, finished,
  100 per page with Previous/Next. Filters by state and text. Actions:
  **Cancel** for a queued or active job, **Retry** for a failed job, **Delete**
  for a job that is not running. A queued job is canceled and deleted
  immediately; its copied account is restored only if no attempt ran, and
  stays deleted otherwise. An active job is marked
  `cancel_requested` and finalized only after the runner confirms or the
  reaper times it out; its slot stays held until then. A late success that
  arrives while the job is still requeued is applied instead of discarded.
  **Clean done jobs** deletes all succeeded, failed and canceled jobs; queued
  and active jobs are kept.
- **Job detail:** state, runner, attempt, finish-acc flag, error and the events
  of one job. The server records assignment, acknowledgement, lease expiration
  and result events itself, so a job is never blank even when the runner sends
  no progress events.
- **Runners:** one row per machine: name, connected, active jobs of slots,
  CPU and RAM, last seen. **New runner** is not needed: a machine registers
  itself with its name and its number of worker sessions, as the main runners
  do. Edit saves name, state, workers and optional proxies in one
  `PUT /api/v3/runners/{id}` transaction. The stored name is authoritative: a
  reconnect keeps it unless `runner.hello` sends `name_changed: true`, and
  `runner.welcome` returns the stored name so the machine adopts the edit.
- **Download:** writes the `username:password:cookie` lines of the
  succeeded jobs that have not been downloaded yet to `phase3-succeeded.txt`,
  the format of `accounts.txt`, and moves their copied accounts to the
  archive in the same transaction. A downloaded job is never returned again.
  Downloaded accounts leave the pending bin but still count toward the total
  harvested target (`GET /api/v1/roblox-accounts/summary` field
  `harvested_total`); `GET /api/v3/summary` reports `pending_download` for
  succeeded jobs not yet exported.
- **Master Board automation:** the server evaluates `auto_buy_below` (available
  Google accounts, `state='available'` and not archived, below threshold → buy
  the shortfall from Mailedu capped at `floor(balance / 126 VND)`), `auto_reg_below`
  (persistent Phase 2 accounts, `state='persistent'` and not archived, below
  threshold → create `phase1_phase2_harvest` jobs for the shortfall minus active
  jobs that will produce consistent accounts) and `phase3_target` (total
  harvested accounts, `state='harvested'` including downloaded/archived rows,
  below target → copy consistent accounts to Phase 3 jobs for the shortfall
  minus active copied jobs, with `max_attempts=1`; failed jobs are not retried
  automatically). A threshold of `0` disables that rule. While
  `phase3.queue_state.paused` is true none of the three rules acts, and no rule
  ever resumes the queue; only an explicit Resume changes it. Each rule runs in
  one transaction under an advisory lock, so repeated ticks create no duplicates.

## 4. Data

All tables live in a PostgreSQL schema named `phase3`. Nothing in the `public`
schema references them and they reference nothing in `public`.

```sql
CREATE SCHEMA phase3;

CREATE TABLE phase3.runners (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    os text NOT NULL DEFAULT '',
    connected boolean NOT NULL DEFAULT false,
    slot_limit integer NOT NULL DEFAULT 1 CHECK (slot_limit BETWEEN 0 AND 10),
    active_slots integer NOT NULL DEFAULT 0 CHECK (active_slots >= 0),
    app_version text NOT NULL DEFAULT '',
    capabilities jsonb NOT NULL DEFAULT '[]',
    cpu_percent double precision NOT NULL DEFAULT 0,
    memory_percent double precision NOT NULL DEFAULT 0,
    last_seen_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE phase3.jobs (
    id uuid PRIMARY KEY,
    type text NOT NULL DEFAULT 'phase3' CHECK (type IN ('phase3')),
    state text NOT NULL DEFAULT 'queued'
        CHECK (state IN ('queued','assigned','running','succeeded','failed','canceled')),
    requested_runner_id uuid REFERENCES phase3.runners(id),
    runner_id uuid REFERENCES phase3.runners(id),
    roblox_account_id uuid,                     -- plain copy of roblox_accounts.id, no FK
    payload jsonb NOT NULL DEFAULT '{}',        -- username, password, cookie
    cookie_hash text NOT NULL,                 -- sha256 hex of the cookie the job was created with
    result jsonb,
    attempt_number integer NOT NULL DEFAULT 0 CHECK (attempt_number >= 0),
    max_attempts integer NOT NULL DEFAULT 1 CHECK (max_attempts BETWEEN 1 AND 100),
    active_attempt_id uuid,
    lease_expires_at timestamptz,
    cancel_requested boolean NOT NULL DEFAULT false,
    error_code text NOT NULL DEFAULT '',
    error_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz
);
CREATE UNIQUE INDEX phase3_jobs_cookie_idx ON phase3.jobs (cookie_hash)
    WHERE state IN ('queued','assigned','running');
CREATE UNIQUE INDEX phase3_jobs_account_idx ON phase3.jobs (roblox_account_id)
    WHERE roblox_account_id IS NOT NULL;
CREATE INDEX phase3_jobs_queue_idx ON phase3.jobs (requested_runner_id, created_at, id)
    WHERE state = 'queued';
CREATE INDEX phase3_jobs_created_idx ON phase3.jobs (created_at DESC, id DESC);
CREATE INDEX phase3_jobs_lease_idx ON phase3.jobs (lease_expires_at, created_at, id)
    WHERE state IN ('assigned','running') AND lease_expires_at IS NOT NULL;

CREATE TABLE phase3.job_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES phase3.jobs(id) ON DELETE CASCADE,
    attempt_id uuid NOT NULL,
    level text NOT NULL DEFAULT 'info',
    phase text NOT NULL DEFAULT '',
    message text NOT NULL,
    data jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX phase3_job_events_job_idx ON phase3.job_events(job_id, id);

CREATE TABLE phase3.queue_state (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    paused boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);
```

Rules:

- A job is one account. The same cookie cannot have two active jobs at once;
  a finished job does not block importing the same cookie again. `cookie_hash`
  is computed once from the cookie the job was created with and is never
  rewritten when the result carries a rotated cookie, so a rotated cookie
  cannot collide with another job.
- A failed attempt is retried until `attempt_number` reaches `max_attempts`;
  then the job is `failed` for good, and **Retry** gives it another attempt.
  A canceled job can also be retried.
- An in-flight attempt always stays counted. When a runner disconnects,
  reconnects, or a lease expires without a result, its assigned/running jobs
  return to `queued` on the same `attempt_number`; the next assignment is the
  next attempt, and once `max_attempts` is reached the job becomes `failed`.
  The runner's `active_slots` resets, and on server start every stored runner
  is disconnected and active attempts are requeued the same way.
- `Lease` fills each runner up to its own `slot_limit`; an idle, less-loaded
  or stale connected runner does not hold back another runner asking for work.
  When `phase3.queue_state.paused` is true, `Lease` hands out no queued job;
  attempts already leased continue until the runner reports their result.
- A job copied from the main app is copied once; its `roblox_account_id` is a
  plain uuid value, not a foreign key.

## 5. Protocol

WebSocket at `GET /api/v3/ws?runner_id=<id>`. The envelopes, the message
types and the payloads are those of the main runner protocol; the only
differences are the address and the tables behind them.

| Machine sends | Server answers |
|---|---|
| `runner.hello` | `runner.welcome` (returns the stored `name`) |
| `runner.ready` | `job.assign` with the job and its cookie in the payload, or `runner.idle` |
| `runner.heartbeat`, with or without an attempt id | `runner.heartbeat_ack` |
| `job.ack` | none |
| `job.event`, `job.progress` | none; stored as job events |
| `job.result` with `{outcome, username?, password?, roblox_cookie, verified_uid?}` | `job.ack_result` |

A successful result must carry `roblox_cookie`. For an ordinary job
`roblox_cookie` must hash to the job's original cookie; cursor passage is the
success contract, so `verified_uid` is not required. For a `finish_acc` job
`roblox_cookie` must be a different, rotated cookie and `verified_uid` must
equal the uid inside the job's original warning cookie; a finish-acc job
cookie without a uid cannot be reported successful. A rotated cookie whose
embedded uid belongs to another account is rejected. `CompleteAttempt` merges
`username`, `password` and `roblox_cookie` (stored as `cookie`) into the job
payload on success. The merged account must have a non-empty username,
password and cookie; otherwise the attempt stays active and the runner can
send a corrected result. A result for a finished job or an attempt superseded by another attempt is
rejected with an explicit `attempt_not_active` error, never acknowledged. A
late success whose job is queued again (lease expired, disconnect, reconnect)
is validated by `job_id` and accepted; a late failure/cancel for a requeued
job is acknowledged without changing it. A result for an active-canceled job
is acknowledged and the job stays `canceled`; a queued-canceled job was
deleted, so its late result returns `attempt_not_active`.

`runner.hello` keeps the saved runner name unless its optional `name_changed`
flag is true; the machine sets it only after a local rename. This lets the
Master Board rename a runner without a reconnect overwriting it, while the
welcome payload lets the reconnecting machine adopt the saved name.

The main app's WebSocket service is written against an interface of the store
operations it needs; the Phase 3 store implements the same interface over the
`phase3` tables. The connection loop exists once.

On the machine, the runner is the existing Rust runner with one more job
handler. It writes the cookie into the shared pool once, renews the lease
while the entry is not passed, and reports the result when the pool cursor
passes the entry (the worker pressed **Next** after the registration). The
cursor also passes an entry skipped as a duplicate, so a job's cookie is
added to the pool exactly once. The assignment's `work.finish_acc` advertises
the job's finish-acc mode. An entry the cursor has not passed within an hour
is reported failed. The VPN change is the machine's own business and is not
visible to the server. That runner handler is not implemented yet.

## 6. HTTP

All routes are under `/api/v3`; anything else under `/api/v3/` returns a JSON
404.

| Method and path | Purpose |
|---|---|
| `GET /api/v3/summary` | Counts per state plus `pending_download` (succeeded jobs not yet exported) |
| `GET /api/v3/runners` | List runners |
| `PUT /api/v3/runners/{id}` | Body `{name, state, workers, proxies?}`; one atomic edit, optional `proxies` replaces the runner's proxy list |
| `GET /api/v3/runners/{id}/proxies` | Runner proxy list as text |
| `PUT /api/v3/runners/{id}/proxies` | Replace the runner proxy list |
| `GET /api/v3/jobs?state=&q=&limit=&offset=` | List jobs (passwords and cookies redacted) |
| `POST /api/v3/jobs` | Body `{text, max_attempts?, runner_id?, finish_acc?, limit?}`; at most 100,000 rows, one job per line; `limit` caps the non-empty rows processed (0 or omitted means all); returns inserted, duplicates, ignored and rejected lines |
| `POST /api/v3/jobs/copy-consistent` | Body `{max_attempts?, runner_id?, finish_acc?, limit?}`; move up to `limit` consistent accounts (0 or omitted means all) from main into Phase 3 jobs pinned to `runner_id` when given, and archive the sources; returns the number inserted |
| `GET /api/v3/queue` | Queue assignment state: `{paused}` |
| `POST /api/v3/queue/pause` | Pause assignment: connected runners receive `runner.idle`, running jobs continue, queued jobs wait |
| `POST /api/v3/queue/resume` | Resume assignment |
| `GET /api/v3/jobs` | Paginated jobs with `items` and `total`; `limit`, `offset`, `state`, `q` |
| `POST /api/v3/jobs/clean-done` | Delete succeeded, failed and canceled jobs (queued and active kept); returns `{cleaned}` |
| `GET /api/v3/jobs/{id}` | One job |
| `GET /api/v3/jobs/{id}/events` | Its events |
| `POST /api/v3/jobs/{id}/cancel` | Cancel; a queued job is deleted and its copied account is restored to consistent only if it never ran, otherwise the account stays deleted; an active job waits for the runner |
| `POST /api/v3/jobs/{id}/retry` | A failed job back to `queued` with one more attempt |
| `DELETE /api/v3/jobs/{id}` | Delete a job that is not running (cascades events) |
| `GET /api/v3/jobs/export` | Download the not-yet-downloaded succeeded jobs as `username:password:cookie` lines and archive their copied accounts |

The queue pause gate is server-side and does not cancel or interrupt attempts already leased; it only stops new `job.assign` envelopes until resumed.

## 7. Layout in the repository

- `internal/store/migrations/009_phase3.sql`: the schema in section 4.
- `internal/store/migrations/010_phase3_consume.sql`: heals main accounts copied
  by older servers.
- `internal/phase3/store.go`: the store operations over the `phase3` tables,
  implementing `runnerhub.Store`.
- `internal/httpapi/phase3.go`: the HTTP routes and the Phase 3 WebSocket
  endpoint bound to the Phase 3 store.
- `internal/httpapi/phase3_test.go`: database-backed API and protocol tests.
- `internal/httpapi/web/phase3.js`, `phase3.css`: the tab. The main
  `index.html` gains one tab button, one section and one script tag.
- `cmd/server/main.go`: mounts the Phase 3 routes and endpoint; the lease
  sweep runs every thirty seconds beside the existing ones. It also starts
  `internal/masterboardautomation`, which evaluates the Master Board
  thresholds every fifteen seconds.

## 8. Not in this design

- The engine's browser Phase 3 (`phase3_harvest` and the combined job types)
  stays in the main app for accounts that run through a proxy. Nothing there
  changes.
- Authentication: the server is reached through the nginx HTTPS proxy in
  production, as the main app is.
