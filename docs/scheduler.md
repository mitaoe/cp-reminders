# Scheduler (Cloudflare Worker)

The Worker in `worker/` fetches contests, queues reminders in D1, wakes the sender and serves the outbox the sender drains. Its place in the design, the data model and the reminder lifecycle are in [architecture.md](architecture.md); this page covers the code, the routes, operations and development.

## Modules

| File | Responsibility |
|---|---|
| `src/index.ts` | Route table and the `fetch` and `scheduled` entry points. An uncaught error is logged and answered with `500 internal error`. |
| `src/router.ts` | Path and method matching; bearer authentication per route. |
| `src/auth.ts` | Bearer parsing and constant-time comparison of SHA-256 digests. |
| `src/core/` | Contest selection, message formatting ([formatter.md](formatter.md)) and the free-text rules of the reminder format ([reminder-format.md](reminder-format.md#free-text)). |
| `src/contests.ts` | The contest snapshot: clist, with the Codeforces API as fallback, and the count of upcoming contests without a contest link. |
| `src/tick.ts` | One [tick](#tick). |
| `src/reminders.ts` | Claim, acknowledgement, lease and sweep SQL. |
| `src/state-fence.ts` | The sender's `{session, generation}` in `meta`: the read that refuses a claim from an older generation, and the conditional write an acknowledgement makes. |
| `src/wake.ts` | The debounced [workflow dispatch](#workflow-dispatch) of `send.yml`. |
| `src/outbox.ts`, `src/admin.ts` | Request validation and handlers for the outbox and admin routes. |
| `src/health.ts`, `src/badge.ts` | The reminder counts each tick stores in `meta`, and the public `/health` and `/badge` routes, which read only `meta`. |
| `src/tips.ts`, `src/preview.ts` | One-off tips from D1, keeping only valid ones; the preview text. |
| `src/config.ts` | `config/rules.json` and `config/tips.json`, bundled at deploy ([formatter.md](formatter.md#selection)). |
| `src/meta.ts`, `src/errors.ts`, `src/http.ts` | `meta` reads and writes, the [error codes](#error-codes), and JSON and text responses. |
| `scripts/render-contract.ts` | Writes `testdata/reminders.json` ([reminder-format.md](reminder-format.md#shared-test-data)). |
| `migrations/` | D1 schema and indexes, applied in order: `0001_init.sql`, `0002_reminders_by_status_updated.sql`, `0003_reminders_twin_key.sql`, `0004_reminder_twins.sql`. |

## Tick

The `*/5 * * * *` cron trigger and `POST /tick` run the same `runTick`:

1. Read `last_tick_at`, the time of the previous successful tick.
2. If there is no contest snapshot, or it is at least 60 minutes old, refresh it:
   - Fetch clist: every contest of the four platforms that starts after 24 hours ago, ordered by start, up to 100, which covers the last day and everything announced, usually several weeks ahead.
   - If clist fails or returns no valid contests, fetch the Codeforces API instead, which needs no key. Its contests that start after 24 hours ago take the place of the Codeforces contests in the snapshot, and the other platforms' contests from that time onward are kept. `last_fetch_error` records the clist failure even when the fallback succeeds.
   - Each refresh updates `last_fetch_at`, `last_fetch_source` and `unlinked_contests` ([architecture.md](architecture.md#d1-tables)).
   - If both fail, the snapshot stays as it is and `last_fetch_error` names both failures.
3. In one transaction:
   - run the sweep, and create the rows of due contests and of missed windows, as the [reminder lifecycle](architecture.md#reminder-lifecycle) defines them;
   - count the reminders that are `queued`, `claimed`, and `failed` or `expired` in the last 24 hours, including the rows just created, store the counts in `reminder_counts`, and record `last_tick_at`.

   One-off tips are read from D1 only when a reminder is due.
4. [Wake](#workflow-dispatch) the sender.

The two intervals do different jobs. The snapshot is refreshed hourly because contest schedules change rarely and clist asks for caching. The tick runs every 5 minutes because it decides when a reminder goes out: a reminder is queued at most 5 minutes after it becomes due, and checking the snapshot costs one query.

Overlapping ticks are harmless: inserts are idempotent, and an extra wake only produces a run that finds an empty outbox.

## Workflow dispatch

A tick dispatches `send.yml` when a row is waiting, that is `queued`, or `claimed` with an expired lease, with its deadline ahead and fewer than 3 attempts, and the last successful dispatch (`last_wake_at`) was at least 4 minutes ago or never.

The request is `POST https://api.github.com/repos/{GH_REPO}/actions/workflows/send.yml/dispatches` with `{"ref": "main"}`, no inputs, `GH_TOKEN` as bearer token and an 8-second timeout ([create a workflow dispatch event](https://docs.github.com/en/rest/actions/workflows#create-a-workflow-dispatch-event)). `GH_REPO` is the variable in `wrangler.jsonc` that names the deployment repository. Any 2xx answer is success: it records `last_wake_at` and removes `last_wake_error`. Any other outcome records `last_wake_error` and leaves `last_wake_at` unchanged, so the next tick dispatches again.

## HTTP API

Bodies are JSON. Authentication is `Authorization: Bearer <token>`.

| Route | Auth | Behaviour |
|---|---|---|
| `GET /health` | none | `{lastTickAt, lastFetchAt, lastFetchSource, lastFetchError, lastWakeError, queued, claimed, failed24h, expired24h, unlinkedContests}`. The two errors are [codes](#error-codes). `queued`, `claimed`, `failed24h` and `expired24h` are the counts stored in `reminder_counts` by the tick at `lastTickAt`; `unlinkedContests` is `unlinked_contests`, or 0. The request reads only the `meta` table. Contains no secrets, no message text and no upstream response text. |
| `GET /badge` | none | The health as a shields.io endpoint badge ([Status badge](#status-badge)). |
| `POST /tick` | `TICK_TOKEN` | Runs one [tick](#tick) and returns `{fetched, queued, woke, errors}`. `errors` holds the full fetch and dispatch errors and the `no contest link` and `missed reminder window` [log lines](#log-lines). |
| `GET /preview` | `ADMIN_TOKEN` | Plain text: the next 10 selected contests whose reminder window has not closed, in the order their windows open, each with the time it is sent in IST and its rendered text. A contest without a contest link is shown as a reminder that will be recorded as failed. |
| `PUT /tips` | `ADMIN_TOKEN` | `{href, tip}` sets a one-off tip for one contest and answers `{ok: true}`. An empty `tip` suppresses the tip for that contest. |
| `DELETE /tips` | `ADMIN_TOKEN` | `{href}` removes a one-off tip and answers `{deleted}`, the number of tips removed. |
| `POST /outbox/claim` | `SENDER_TOKEN` | `{claimId, state?}` → `{items: [{key, text, startUtc, deadlineUtc}]}`, at most 5, ordered by start and key. In one transaction with the sweep, it moves `queued` rows, and `claimed` rows whose lease has expired, to `claimed` under `claimId`, raising `attempts`. Rows past their deadline or out of attempts are not claimed. `state` is `{session, generation}`: a non-empty string of at most 100 characters and a non-negative integer. A claim whose `state` names the stored session with a lower generation than the stored one is refused with `409` and `{error: "stale state", generation}`, the stored generation, and nothing is swept or claimed. A claim without `state`, with another session, or with nothing stored is served. |
| `POST /outbox/ack` | `SENDER_TOKEN` | `{claimId, results: [{key, status: "sent" \| "failed" \| "rejected", messageId?, error?}], state?}` applies the lifecycle transitions ([architecture.md](architecture.md#reminder-lifecycle)) and answers `{applied}`, the number of rows changed. Results for rows held by another claim are ignored. An ack that carries `state` stores it in the same transaction, also when `results` is empty, when nothing is stored, the session differs or the generation is higher; a lower or equal generation of the same session leaves the stored one. |

Request rules:

- Tokens are accepted only in the `Authorization` header, never in the query string. A missing or wrong token answers `401`, and so does any request to a route whose secret is not set.
- Authentication runs before the request body is read.
- A known path with the wrong method answers `405`; an unknown path answers `404`.
- An invalid body answers `400` with `{error}` and changes nothing: `href` must be an `http` or `https` URL of at most 500 characters, `claimId` a non-empty string of at most 100 characters, `results` an array of at most 100 entries, each with a non-empty `key` and one of the three statuses, and `state`, when present, as described above.
- `tip` must be the empty string or free text of at most 500 code points as [reminder-format.md](reminder-format.md#free-text) defines it. A one-off tip affects reminders queued after it is set; text already in the outbox does not change.
- An ack stores at most 500 characters of each `error` and 200 of each `messageId`.

```sh
BASE=https://cp-reminders.c122.workers.dev

curl "$BASE/health"
curl "$BASE/badge"
curl -X POST -H "Authorization: Bearer $TICK_TOKEN" "$BASE/tick"
curl -H "Authorization: Bearer $ADMIN_TOKEN" "$BASE/preview"

curl -X PUT -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"href":"https://www.codechef.com/START264","tip":"bring snacks"}' "$BASE/tips"
curl -X PUT -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"href":"https://www.codechef.com/START264","tip":""}' "$BASE/tips"
curl -X DELETE -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"href":"https://www.codechef.com/START264"}' "$BASE/tips"
```

The second `PUT` suppresses the tip for that contest; the `DELETE` removes the one-off tip.

## Status badge

`GET /badge` returns `{schemaVersion: 1, label: "bot", labelColor: "2f373f", message, color}` with `Cache-Control: max-age=300`. The states are ordered by what to fix first, and the first matching state wins:

| State | Condition | `message` | `color` |
|---|---|---|---|
| down | no readable tick time, or none in the last 15 minutes | `never ticked` / `no tick for 23m` | `de2a39` (red) |
| sender unreachable | `lastWakeError` is set | `dispatch failing` | `de2a39` (red) |
| failing | `failed24h + expired24h > 0` | `2 missed in 24h` | `de2a39` (red) |
| unlinked contest | `unlinkedContests > 0` | `degraded: contest link` | `dbab09` (yellow) |
| degraded | `lastFetchError` is set | `degraded: clist` | `dbab09` (yellow) |
| healthy | otherwise | `ok` | `29c64d` (green) |

The counts behind `failing` are those of the last tick, so while ticks run they are at most 5 minutes old; when ticks stop, the badge turns `down` after 15 minutes, which takes precedence over the counts.

A tick that cannot start the sender turns the badge red at once, before any reminder is missed. It stays red until a dispatch succeeds, so a fault that outlasts its reminders stays visible. A single transient GitHub error clears on the next tick, which retries the dispatch. The badge carries no error; `/health` has its code.

A contest without a contest link comes before a failing clist: it is a certain miss once that contest is due, and only a change to the formatter prevents it, while a clist failure is covered by the Codeforces fallback and the last snapshot and usually clears by itself.

The README shows the badge through `https://img.shields.io/endpoint?url=<WORKER_URL>/badge&logo=cloudflare&logoColor=959da5` ([shields.io endpoint badge](https://shields.io/badges/endpoint-badge)), whose logo colour is the grey of GitHub's logo on its badge. The URL sets no `labelColor` or `color`, which would override the endpoint's. shields.io caches the rendered image for another 300 seconds (`max-age=300, s-maxage=300`), so the image can be up to two cache periods old. The healthy message carries no time: green already means the last tick is at most 15 minutes old.

The badge sits next to GitHub's workflow badge, so the label, green and red match it. GitHub draws vertical gradients (label `#444D56` to `#24292E`, passing `#34D058` to `#28A745`, failing `#D73A49` to `#CB2431`), while shields.io's flat style paints one colour under an overlay that adds 10% `#bbb` at the top and 10% black at the bottom. Each colour is chosen so that, under that overlay, it averages to the middle of GitHub's gradient. GitHub's workflow badge has no warning state; degraded uses Primer's yellow `dbab09`.

## Error codes

`last_fetch_error`, `last_wake_error` and the matching `/health` fields hold a code from a fixed set, so upstream response text, such as GitHub's reason for refusing a token, never becomes public:

| Code | Cause |
|---|---|
| `HTTP <status>` | The upstream service answered with a status outside 2xx. |
| `timeout` | The request did not finish within 8 seconds. |
| `network error` | The request got no answer, for example a failed connection or name lookup; also any failure not listed here. |
| `invalid response` | The body was not valid JSON or had no contest list, or Codeforces reported a failure. |
| `no contests` | clist or Codeforces returned no valid contests starting after 24 hours ago. |

`last_fetch_error` names each source that failed, such as `clist: HTTP 502` or `clist: timeout; codeforces: HTTP 503`; `last_wake_error` is the code alone. The full error, including up to 200 characters of the response body for a failed dispatch, is written to the Worker's log and returned by `POST /tick`.

A contest record with a missing field, a field of the wrong type, a number that is not finite or a start time that does not parse is dropped. Every snapshot the Worker saves holds only records that passed this check.

## Log lines

The Worker's log is kept by Workers Logs (`observability` in `wrangler.jsonc`) and shown in the Cloudflare dashboard, or live with `pnpm exec wrangler tail` in `worker/`. The Worker writes these lines with `console.error`:

| Line | When |
|---|---|
| `clist fetch failed: …`, `codeforces fetch failed: …` | A fetch fails; the full error. |
| `workflow dispatch failed: …` | A dispatch fails; the full error. |
| `<source>: dropped <n> malformed contest record(s)` | A fetch from `clist` or `codeforces` drops malformed records ([Error codes](#error-codes)). |
| `<n> upcoming contest(s) without a contest link` | A snapshot refresh finds selected contests whose deadline is ahead and whose link has no contest-page shape ([formatter.md](formatter.md#contest-links)). |
| `no contest link: <key>` | The tick records such a contest's reminder as `failed`. |
| `missed reminder window: <key>` | The tick records a contest whose reminder window lay entirely between the previous successful tick and this one as `expired` with `missed_window`. |
| `contest name replaced by the fallback name: <key>` | The tick queues a reminder whose name could not be made valid free text ([formatter.md](formatter.md#contest-names)). |
| `ignoring the stored tip for <href>: not a valid tip` | Tips are loaded and a one-off tip in D1 is not valid free text. |

## D1 behaviour the code depends on

| Behaviour | Used for | Verified by |
|---|---|---|
| `batch()` runs its statements in order as one transaction and returns one result per statement ([D1 Worker API](https://developers.cloudflare.com/d1/worker-api/d1-database/)) | Snapshot save, sweep and claim, tick, ack | Overlapping-claim and overlapping-tick tests |
| `meta.changes` per statement | The `queued` and `applied` counts | Tick and ack tests |
| `UPDATE … RETURNING` and `INSERT … ON CONFLICT DO NOTHING` | Claim, queueing, recording missed windows once, upserts | `test/claim.test.ts` and `test/tick.test.ts` against the local D1 engine |

## Deployment

`deploy.yml` deploys every release ([workflow.md](workflow.md#deployyml-deploy-the-worker)). The first deployment of a Worker is done by hand, with commands run in `worker/` and the Cloudflare account logged in (`pnpm exec wrangler login`):

1. Create the database with `pnpm exec wrangler d1 create cp-reminders` and put its `database_id` in `wrangler.jsonc`. Set `vars.GH_REPO` to the deployment repository.
2. Apply the schema: `pnpm run db:migrate:remote`.
3. Deploy with the secrets. `wrangler deploy` fails while any secret in `secrets.required` is missing ([secrets](https://developers.cloudflare.com/workers/configuration/secrets/)), so the first deploy passes them in a JSON file kept outside the repository:

   ```sh
   pnpm exec wrangler deploy --secrets-file /path/to/secrets.json
   ```

   The file holds the Worker secrets listed in [architecture.md](architecture.md#secrets). Later deploys, by `deploy.yml` or by `pnpm run deploy`, keep the stored secrets.

4. Check `/health`, `/preview` and `POST /tick` with the commands under [HTTP API](#http-api). A cron trigger can take up to 15 minutes to start firing after the first deploy ([cron triggers](https://developers.cloudflare.com/workers/configuration/cron-triggers/)).

### Optional second trigger

An external scheduler can call `POST /tick` as well, for example a cron-job.org job: URL `$BASE/tick`, every 5 minutes, method POST, header `Authorization: Bearer <TICK_TOKEN>`.

## Development

Scripts, run in `worker/` with `pnpm run <script>`:

| Script | Runs |
|---|---|
| `types` | `wrangler types --strict-vars false`, which writes `worker-configuration.d.ts`. |
| `typecheck` | `types`, then `tsc --noEmit`. |
| `test` | `types`, then Vitest in the Workers runtime with a local D1. |
| `contract` | `node scripts/render-contract.ts`, which writes `testdata/reminders.json` ([reminder-format.md](reminder-format.md#shared-test-data)). |
| `db:migrate:local`, `db:migrate:remote` | Apply `migrations/` to the local D1 used by `wrangler dev`, or to the production database. |
| `dev` | `wrangler dev --test-scheduled`. |
| `deploy` | `wrangler deploy`. |

Tests run on [`@cloudflare/vitest-plugin`](https://developers.cloudflare.com/workers/testing/vitest-integration/get-started/write-your-first-test/). `test/setup.ts` applies `migrations/` to the test database. Outbound HTTP goes through an injected fetcher in unit tests and a spy on `globalThis.fetch` in route tests, so no test reaches the network. The tests take every time and limit from the configuration and from the constants exported by the modules (lease, attempts, claim size, wake debounce, snapshot age, badge threshold, length limits), so changing any of them needs no test changes.

The test secrets are defined once, as `TEST_SECRETS` in `vitest.config.ts`. Wrangler reads the keys in `secrets.required` from `.dev.vars`, `.env` or `process.env` and warns about missing ones ([local secrets](https://developers.cloudflare.com/workers/configuration/secrets/#local-development-with-secrets)), so the config copies `TEST_SECRETS` into `process.env`. The same object is passed as `miniflare.bindings`, which take precedence over the Wrangler configuration ([Vitest configuration](https://developers.cloudflare.com/workers/testing/vitest-integration/configuration/)), so a developer's own `.dev.vars` never reaches the tests.
