# Scheduler (Cloudflare Worker)

The Worker in `worker/` fetches contests, queues reminders in D1, wakes the sender and serves the outbox the sender drains. The design is in [architecture.md](architecture.md); this page covers the code, operations and development.

## Modules

| File | Responsibility |
|---|---|
| `src/index.ts` | Route table and the `fetch` and `scheduled` entry points. |
| `src/router.ts` | Path and method matching; bearer authentication per route. |
| `src/auth.ts` | Bearer parsing and constant-time comparison of SHA-256 digests. |
| `src/core/` | Contest selection, message formatting ([formatter.md](formatter.md)) and the free-text rules of the reminder format ([reminder-format.md](reminder-format.md)). |
| `src/contests.ts` | Contest snapshot of the contests that start from 24 hours ago onward: clist, with the Codeforces API as fallback, and the count of upcoming contests without a contest link. |
| `src/tick.ts` | One tick: refresh the snapshot, queue due reminders or record them as `no_contest_link` failures, record windows that lay entirely between the previous successful tick and this one as `missed_window`, expire, store the counts, wake. |
| `src/reminders.ts` | Claim, acknowledgement, lease and expiry SQL. |
| `src/state-fence.ts` | The `{session, generation}` state in `meta`: the read that refuses a claim carrying an older generation, and the conditional write an acknowledgement makes. |
| `src/wake.ts` | `workflow_dispatch` of `send.yml`, debounced. |
| `src/outbox.ts`, `src/admin.ts` | Request validation and handlers for the outbox and admin routes. |
| `src/health.ts`, `src/badge.ts` | The reminder counts each tick stores in `meta`, and the public `/health` and `/badge` routes, which read only `meta`. |
| `src/tips.ts`, `src/preview.ts` | One-off tips from D1, keeping only valid ones; the preview text. |
| `src/config.ts` | `config/rules.json` and `config/tips.json`, bundled at deploy. |
| `scripts/render-contract.ts` | Writes `testdata/reminders.json`, the formatter's output that the sender's tests check ([shared test data](reminder-format.md#shared-test-data)). |
| `migrations/` | D1 schema and indexes, applied in order (`0001_init.sql`, `0002_reminders_by_status_updated.sql`). |

`POST /tick` and the `*/5 * * * *` cron trigger run the same `runTick` ([tick flow](architecture.md#tick-workers-cron-every-5-minutes), [reminder lifecycle](architecture.md#reminder-lifecycle)).

## HTTP API

The routes and their contracts are in [architecture.md](architecture.md#worker-http-api). In addition:

- Tokens are accepted only in the `Authorization` header, never in the query string.
- Authentication runs before the request body is read.
- A known path with the wrong method answers 405; an unknown path answers 404.
- `href` is limited to 500 characters, `claimId` to 100, and an ack to 100 results.
- An ack result's `status` is `sent`, `failed` or `rejected`; any other value is refused with 400.
- `tip` must be the empty string, which suppresses the tip, or free text of at most 500 code points as [reminder-format.md](reminder-format.md#free-text) defines it: no link, domain, IP address, phone number or invisible character. Any other tip is refused with 400.
- A one-off tip affects reminders queued after it is set; text already in the outbox does not change.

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

`/health` reports a failed fetch or dispatch only as a code ([error codes](architecture.md#error-codes)). The full error is in the `POST /tick` response and in the Worker's log: Workers Logs in the Cloudflare dashboard, or live with `pnpm exec wrangler tail` in `worker/`.

The Worker also logs, with `console.error`:

| Line | When |
|---|---|
| `<n> upcoming contest(s) without a contest link` | A snapshot refresh finds selected contests whose link has no contest-page shape ([formatter.md](formatter.md#contest-links)); `/health` shows the count as `unlinkedContests`. |
| `<source>: dropped <n> malformed contest record(s)` | A fetch from `clist` or `codeforces` drops records that lack a required field, hold a field of the wrong type or a number that is not finite, or have a start time that does not parse ([architecture.md](architecture.md#error-codes)). |
| `no contest link: <key>` | The tick records such a contest's reminder as `failed`; `POST /tick` also returns the line in `errors`. |
| `missed reminder window: <key>` | The tick records a contest whose reminder window lay entirely between the previous successful tick and this one as `expired` with `missed_window`; `POST /tick` also returns the line in `errors`. |
| `contest name replaced by the fallback name: <key>` | The tick queues a reminder whose name could not be made valid free text. |
| `ignoring the stored tip for <href>: not a valid tip` | Tips are loaded and a one-off tip in D1 is not valid free text. |

## D1 behaviour the code depends on

| Behaviour | Used for | Verified by |
|---|---|---|
| `batch()` runs its statements in order as one transaction and returns one result per statement ([D1 Worker API](https://developers.cloudflare.com/d1/worker-api/d1-database/)) | Snapshot save, sweep and claim, tick, ack | Overlapping-claim and overlapping-tick tests |
| `meta.changes` per statement | The `queued` and `applied` counts | Tick and ack tests |
| `UPDATE … RETURNING` and `INSERT … ON CONFLICT DO NOTHING` | Claim, queueing, recording missed windows once, upserts | `test/claim.test.ts` and `test/tick.test.ts` against the local D1 engine |

## Deployment

Releases are deployed by `deploy.yml` in the deployment repository when a Sync fork brings in a change to `worker/`, `package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml` or `deploy.yml` ([README](../README.md#where-it-runs); [workflow.md](workflow.md#deployyml-deploy-the-worker)). The first deployment of a new Worker is done by hand, with commands run in `worker/` and the Cloudflare account logged in (`pnpm exec wrangler login`):

1. Create the database with `pnpm exec wrangler d1 create cp-reminders` and put its `database_id` in `wrangler.jsonc`; `vars.GH_REPO` names the deployment repository.
2. Apply the schema: `pnpm run db:migrate:remote`.
3. Deploy with the secrets. `wrangler.jsonc` lists them under `secrets.required`, and `wrangler deploy` fails while any is missing ([secrets](https://developers.cloudflare.com/workers/configuration/secrets/)), so the first deploy passes them in a JSON file kept outside the repository:

   ```sh
   pnpm exec wrangler deploy --secrets-file /path/to/secrets.json
   ```

   The file holds the Worker secrets listed in [architecture.md](architecture.md#secrets). `TICK_TOKEN`, `ADMIN_TOKEN` and `SENDER_TOKEN` are distinct random values (`openssl rand -base64 32`); `SENDER_TOKEN` is also a secret of the deployment repository. Later deploys, by `deploy.yml` or by `pnpm run deploy`, keep the stored secrets, and a single secret changes with `pnpm exec wrangler secret put <NAME>`.

4. Check `/health`, `/preview` and `POST /tick` with the commands above. A new cron trigger can take up to 15 minutes to start firing ([cron triggers](https://developers.cloudflare.com/workers/configuration/cron-triggers/)).

### Optional second trigger

An external scheduler can call `POST /tick` as well, for example a cron-job.org job: URL `$BASE/tick`, every 5 minutes, method POST, header `Authorization: Bearer <TICK_TOKEN>`.

## Development

```sh
pnpm run typecheck          # wrangler types, then tsc --noEmit
pnpm test                   # wrangler types, then Vitest in the Workers runtime with a local D1
pnpm run contract           # regenerate testdata/reminders.json from the formatter
pnpm run db:migrate:local   # apply migrations/ to the local D1 used by wrangler dev
pnpm run dev                # wrangler dev --test-scheduled
```

Tests run on [`@cloudflare/vitest-plugin`](https://developers.cloudflare.com/workers/testing/vitest-integration/get-started/write-your-first-test/). `test/setup.ts` applies `migrations/` to the test database. Outbound HTTP goes through an injected fetcher in unit tests and a spy on `globalThis.fetch` in route tests, so no test reaches the network.

`pnpm run contract` runs `scripts/render-contract.ts` with Node, which executes TypeScript directly. Run it after any change to the formatter, its configuration or the contest fixtures, and commit the regenerated file; a Worker test fails while the file is out of date.

The test secrets are defined once, as `TEST_SECRETS` in `vitest.config.ts`. Wrangler reads the keys in `secrets.required` from `.dev.vars`, `.env` or `process.env` and warns about missing ones ([local secrets](https://developers.cloudflare.com/workers/configuration/secrets/#local-development-with-secrets)), so the config copies `TEST_SECRETS` into `process.env`. The same object is passed as `miniflare.bindings`, which take precedence over the Wrangler configuration ([Vitest configuration](https://developers.cloudflare.com/workers/testing/vitest-integration/configuration/)), so a developer's own `.dev.vars` never reaches the tests.
