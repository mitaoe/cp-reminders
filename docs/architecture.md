# Architecture

The bot posts a reminder for each selected programming contest into the Announcements group of a WhatsApp Community, 45 minutes before the contest starts. It runs entirely on free hosted services. This page covers the requirements, the design and its trade-offs, the data model and how failures are handled and reported. The component pages cover the details: [scheduler.md](scheduler.md) (the Worker), [sender.md](sender.md), [workflow.md](workflow.md), [formatter.md](formatter.md) and [reminder-format.md](reminder-format.md).

## Requirements

| | |
|---|---|
| What | One reminder per selected contest (Codeforces, CodeChef, LeetCode, AtCoder), in the community's message format ([reminder-format.md](reminder-format.md)). |
| Where | Exactly one chat: the community's Announcements group. Never any other group or person. |
| Delivery | Effectively once: no duplicates, and the goal of no silent misses. How each kind of miss is reported, and where reporting has gaps, is in [How misses are reported](#how-misses-are-reported). |
| Cost | $0, with no credit card. |
| Volume | 1–4 messages a day. |

## Constraints

| | |
|---|---|
| WhatsApp | No official API can post into a Community's Announcements group ([research](research/official-whatsapp-apis.md)). The sender is therefore an unofficial linked device (whatsmeow) on a spare number. Its session keys rotate on every connection and must be saved after every run, and only one connection may be live at a time. |
| Cloudflare Workers Free | 10 ms CPU per invocation, 5 cron triggers per account, 100,000 requests a day [1]. |
| Cloudflare D1 Free | 5 million rows read and 100,000 rows written a day, 500 MB per database [2]. |
| GitHub Actions | A concurrency group holds at most one pending run [3] ([workflow.md](workflow.md#sendyml-drain-the-outbox)). |

## Decisions and trade-offs

| Decision | Reason | Accepted trade-off |
|---|---|---|
| Post through an unofficial linked device (whatsmeow). | No official API reaches a Community's Announcements group ([research](research/official-whatsapp-apis.md)). | Unofficial clients break WhatsApp's Terms, and the account can be restricted or banned; WhatsApp publishes no thresholds ([research](research/report.md#ban-risk)). |
| The device is a dedicated spare number that is a community admin; the owner's main number stays the community owner. | A ban then costs a SIM, not the owner's personal account or the community. A linked device can read every chat on its account, so no personal chats are exposed. | The spare phone must be used regularly, or the device is logged out and must be paired again ([sender.md](sender.md#pairing)). |
| Reminders go to the Announcements group only. The sender enforces this: it refuses any chat that is not a community announcements group in which it is admin. | Members of the community's other groups should not receive reminders. | None; reminders appear wherever the community's Announcements group is shown. |
| Every rated Codeforces round, CodeChef Starters, LeetCode Weekly and Biweekly, and AtCoder Beginner Contests get a reminder, not only the ones someone would remember to post ([formatter.md](formatter.md#selection)). | The contests the community follows, checked against the community's 233 manual reminders from August 2025 to November 2026 ([formatter.md](formatter.md#tests)). | Unrated Codeforces rounds, Kotlin Heroes, other CodeChef and AtCoder series and anything longer than 5 hours get no reminder. Members get a reminder for every selected contest, for example every Sunday 8 AM LeetCode Weekly. Changing the selection is an edit to `worker/config/rules.json`. |
| Codeforces rounds of pure divisions (Div. 1 to Div. 4) starting together get one reminder, named with every division present, such as `(Div. 1 + Div. 2 + Div. 3)`, with the link of the highest-numbered division. | One post per contest slot, as the community posts them. | Participants of the other divisions get the link of the highest-numbered division. |
| A reminder is due exactly 45 minutes before the start, with no rounding: an 8:00 PM contest is announced at 7:15 PM and an 8:05 PM contest at 7:20 PM. | Enough notice to join, close enough to the start to be remembered. | Posts land up to about 2 minutes after the due time: the cron fires every 5 minutes, the GitHub job takes seconds to start, and the sender waits a random 0–90 seconds so its sends are not machine-regular. |
| A reminder that cannot be sent at least 10 minutes before the start is dropped and reported. | A reminder in the last minutes before a contest is noise. | An outage longer than the 35-minute window misses reminders ([Failure handling](#failure-handling)). |
| The text copies the community's manual format exactly and is sent as plain text, never with a link preview. | Familiar posts; previews clutter the group. | None. |
| A reminder links only to the contest's page, in one fixed shape per platform ([formatter.md](formatter.md#contest-links)). A selected contest whose link has no such shape is not posted, and is reported as a miss. | The sender accepts no other link, so such a reminder could never be posted. Whether a contest is reminded is decided by the rules alone, so a link the formatter cannot read becomes a visible miss, never a silent skip. | That contest's reminder is missed until the formatter learns the link shape. |
| Tips come from pools of owner-approved lines per contest type, plus one-off overrides; nothing is generated at send time ([formatter.md](formatter.md#tips)). | The owner's voice with variety, so the same contest type does not repeat one line every time. | Contests outside those types carry no tip unless the owner sets an override. |
| The sender posts only texts in the agreed reminder format ([reminder-format.md](reminder-format.md)), and at most 8 in any 24 hours ([sender.md](sender.md#content-checks)). | Whoever controls the Worker, its deployment or `ADMIN_TOKEN` can put text into the outbox. The sender, which holds the WhatsApp session, keeps the bot's number from posting anything but contest reminders, and from bursts that risk a ban. | The format is a contract between the formatter and the sender, checked in both languages against shared test data; a platform or format change needs both changed. A refused text is not posted and not retried, so that reminder is missed and reported. The limit is counted from `sent.json`, which whoever holds `GH_TOKEN` can roll back, so it bounds bursts within the runs that complete rather than the total over time. |
| Each contest gets one reminder, ever. A contest rescheduled after its reminder was queued gets no second reminder and no correction. | Two reminders for one contest irritate members. Correcting the first is not practical: WhatsApp allows edits only within 20 minutes of sending ([whatsmeow `EditWindow`](https://pkg.go.dev/go.mau.fi/whatsmeow#pkg-constants)), which ends 25 minutes before the start, sooner than most delays are announced. | A reminder can show an outdated start time when a contest is delayed after it was posted. Of the community's 233 manual reminders, 8 of the 32 `MANUAL_SLIPS` entries in `worker/test/core/format.test.ts` are contests that started 10 to 15 minutes after the posted time. |
| Contest names are taken as clist reports them when the reminder is queued, made valid free text ([formatter.md](formatter.md#contest-names)). | Rounds are usually named well before they start, and the snapshot refreshes hourly. | A round still under a placeholder name ("Codeforces Round (Div. 2)") is announced under it. |
| clist.by is the contest source, with the Codeforces API as the only fallback. | One authenticated call covers all four platforms; Codeforces has an official keyless API. | While clist is down, CodeChef, LeetCode and AtCoder reminders rely on the last snapshot, so contests listed during the outage are missed. |
| Everything runs on free tiers: Cloudflare Workers and D1 schedule, GitHub Actions sends. | $0 with no card. | GitHub's terms exclude runners for work "unrelated to" the software project, which a notifier arguably is. Runners connect from datacenter addresses, which reports associate with more WhatsApp restrictions ([research](research/free-hosting.md)). |
| A failed send is retried by later runs, up to 3 claims per reminder and until its deadline, then reported; there is no paid fallback. A send that may have reached the group without WhatsApp confirming it is recorded as sent and flagged, not retried. | Most failures (a slow connection, a dropped run) clear on the next run. A possible miss, which the owner can check and repair by hand, costs less than a possible duplicate in the live group. | When the session is logged out, every reminder misses until the number is paired again; the failure email carries each text to post by hand. An unconfirmed send may leave a reminder missing from the group until the owner checks it. |
| The bot covers contests on Codeforces, CodeChef, LeetCode and AtCoder only. Other events (college contests, hackathons, other platforms) are posted by hand. | Those events are one-offs with registration details that differ each time. | Someone has to post them; they do not appear in `/preview`. |
| The code is public, and the bot runs from a fork that alone holds the secrets ([Repositories](#repositories)). | Pull requests are reviewed before they can run anywhere with a secret. | Every workflow on the fork can read the bot's secrets ([Repositories](#repositories)). |
| The Worker serves its API on its public `workers.dev` address, without a rate limit, and answers `/health` and `/badge` without a token. | No custom domain or paid plan is needed; every route that changes anything requires a token. | Anyone can send requests to that address and use up a daily free quota, after which reminders fail until 00:00 UTC. `/health` and `/badge` read only the `meta` table, about ten rows, so reaching D1's 5 million rows read a day [2] through them takes far more requests than the Workers Free limit allows. That limit, 100,000 requests a day per Cloudflare account, shared with every other Worker on the account, is the one an attacker can reach. Beyond it requests fail with error 1027, and whether cron triggers still run then is not documented. While it lasts, the badge and `/health` fail too; after recovery, the first tick records the reminders whose window lay entirely in the outage as missed, up to 24 hours back. A custom domain with a Cloudflare WAF rate-limiting rule helps only with `workers_dev: false` and `preview_urls: false` in `wrangler.jsonc` (preview URLs default to the value of `workers_dev`) and the badge URL and `WORKER_URL` moved to that domain. |
| The sender authenticates to the Worker with `SENDER_TOKEN` alone, and the Worker trusts its acknowledgements. | The token exists only as a Worker secret and a secret of the deployment repository, where every workflow is already trusted with the bot's other secrets. | Whoever holds `SENDER_TOKEN` can claim reminders and acknowledge them as `sent` without posting them; those reminders are missed and the badge stays green. |

## Components

```mermaid
flowchart LR
  subgraph CF[Cloudflare]
    W[Worker: scheduler and outbox API]
    D[(D1)]
    W <--> D
  end
  CRON[Workers cron, every 5 min] --> W
  W -->|contests| CL[clist.by API]
  W -.->|fallback| CFAPI[Codeforces API]
  W -->|workflow_dispatch| GH
  subgraph GH[GitHub Actions: send.yml]
    S[sender: Go, whatsmeow]
    ST[(branch state)]
    S <--> ST
  end
  S -->|claim, ack| W
  S -->|text| WA[WhatsApp Announcements group]
```

| Component | Responsibility | Never |
|---|---|---|
| Core (`worker/src/core/`) | Pure functions: select contests, decide which reminders are due, render the text, check free text. | Performs I/O. |
| Worker (`worker/`, [scheduler.md](scheduler.md)) | Fetches and caches contests, queues due reminders, wakes the sender, serves the outbox, reports health and a status badge. | Talks to WhatsApp or knows the target chat. |
| Sender (`sender/`, [sender.md](sender.md)) | Claims queued reminders, checks that each is a reminder in the agreed format, posts it to the one allowed chat, reports results, saves the WhatsApp session. | Decides what to send or when, accepts a destination over the network, or posts a text that is not a reminder. |
| Workflows (`.github/workflows/`, [workflow.md](workflow.md)) | Run the sender with its secrets one run at a time and save its state, deploy the Worker, run the checks, and manage stale issues. | Carry message text: the dispatch is only a wake-up. |

## Design decisions

1. **The sender pulls from an outbox.** The Worker writes due reminders to a durable outbox in D1, and a dispatch only means "wake up and drain it". Every run drains everything pending, so a cancelled or dropped run loses nothing, and message text never appears in workflow inputs or logs.
2. **State lives in D1, not KV.** Deduplication and claiming need atomic, read-your-writes operations: `INSERT … ON CONFLICT DO NOTHING`, `UPDATE … RETURNING`, and `batch()`, which runs as one transaction [4]. KV changes can take 60 seconds or more to reach other locations [5], and its free tier allows 1,000 writes a day. D1's documentation promises general SQLite compatibility rather than these statements by name [6], so the Worker tests run them against the local D1 engine ([scheduler.md](scheduler.md#d1-behaviour-the-code-depends-on)).
3. **Contests have a natural identity.** A reminder's key is `<resource_id>|<link>`, where the link is the canonical contest link when the contest has one and the raw href otherwise, the same whichever source supplied it. A contest is therefore reminded at most once, even when its start time changes or its page appears in another URL shape, such as `http` for `https`, with or without `www.` or a trailing `/`, or Codeforces `/contest/` for `/contests/`.
4. **Text is rendered once, when the reminder is queued.** The stored text is exactly what is sent, which makes the outbox an audit log.
5. **The sender decides what may be posted, and where.** `ANNOUNCE_JID` is a secret of the deployment repository, and the sender checks the target and every text itself ([sender.md](sender.md#content-checks)). A compromised Worker can therefore at most post contest reminders, with links only to contest pages of the four platforms, into Announcements.
6. **Two independent guards against duplicates.** D1's primary key on the reminder key, and the sender's own `sent.json`, which covers a message that was sent but whose acknowledgement was lost.
7. **The session lives on a single-commit branch.** Branch `state` of the deployment repository holds the sender's state files ([sender.md](sender.md#state-files)). Each run that changes the state force-pushes one commit with a lease check, so the repository does not grow, and the workflow's concurrency group serialises the writes. The push happens in a separate job that takes only those files from the sender's job, so the only token that writes to the repository never runs alongside the sender's code ([workflow.md](workflow.md#sendyml-drain-the-outbox)).
8. **The Worker fences the sender's state.** Every claim carries the generation of the state the run started from, and the Worker refuses a claim from an older generation than an acknowledgement has reported, so a run never starts from a rolled-back session or delivery log ([sender.md](sender.md#recovering-from-a-stale-state)).

## Repositories

- **[mitaoe/cp-reminders](https://github.com/mitaoe/cp-reminders)** holds the code. It has no secrets, and the bot never runs from it. Its `main` changes only through pull requests whose CI checks pass ([CONTRIBUTING.md](../CONTRIBUTING.md#pull-requests)); force pushes and deletion are blocked. `.github/CODEOWNERS` requests a review from @adityakotkar47 on every pull request opened by another account, except while it is a draft. GitHub never requests a review from a pull request's own author, and no approval is required, so @adityakotkar47 merges his own pull requests once CI passes.
- **The deployment repository**, [adityakotkar47/cp-reminders](https://github.com/adityakotkar47/cp-reminders), is a fork of it and runs the bot. It alone has the bot's [secrets](#secrets), the repository variable `BOT_DEPLOYMENT=true` that enables `send.yml` and `deploy.yml` ([workflow.md](workflow.md#where-they-run)), and branch `state`. Its rulesets block deletion and force pushes on `main` and deletion of `state`. A release is a Sync fork ([CONTRIBUTING.md](../CONTRIBUTING.md#releasing)).

No secret is stored in the public repository because anyone with write access to a repository can run its workflows from their own branch, and a workflow can read every secret of its repository. The sender keeps WhatsApp IDs out of its public logs and job summaries ([sender.md](sender.md#public-output)), and GitHub masks secrets in logs.

What this accepts:

- Every workflow on the fork can read the bot's secrets. `deploy.yml` runs pnpm, Wrangler and the locked dependencies with the Cloudflare token, applies `worker/migrations` to the production D1 database and deploys a Worker that holds its own secrets ([workflow.md](workflow.md#deployyml-deploy-the-worker)).
- Every version of `session.db.age` that branch `state` ever held stays downloadable by commit ID, from the fork and through `mitaoe/cp-reminders`, since forks share git objects. The `state` artifact that a send run uploads holds the same file, is kept for one day and can be downloaded by any signed-in GitHub user. Each copy is encrypted to `AGE_IDENTITY` and unreadable without it, and holds the keys of the linked device it belongs to. Rotating `AGE_IDENTITY` pairs another device under another key and logs out the first one, which makes every copy sealed before the rotation useless ([Secrets](#secrets)).

A recreated deployment repository must be a fork of `mitaoe/cp-reminders`, so that Sync fork works. It needs all of its secrets and the variable `BOT_DEPLOYMENT=true` set again (`gh variable set BOT_DEPLOYMENT --body true --repo adityakotkar47/cp-reminders`), Actions enabled, its rulesets created again, the device paired again ([sender.md](sender.md#pairing)), since branch `state` is lost with it, and `GH_TOKEN`'s repository access selected again, since the token is bound to the repository, not its name.

## Data model

All timestamps are stored in UTC as ISO 8601 with `Z`. IST appears only in the rendered text.

### D1 tables

Schema: the files in [`worker/migrations/`](../worker/migrations/), applied in order.

| Table | Role | Shape |
|---|---|---|
| `contest_snapshot` | Cache of the contests that start from 24 hours ago onward | One row, overwritten as a whole on each refresh, with its `source` (`clist` or `codeforces`) and `fetched_at`. `payload` is the normalised `Contest[]` JSON. The contests of the last 24 hours let a tick record the reminder windows that lay entirely between it and the previous successful tick. |
| `reminders` | Outbox and audit log | One row per reminder, kept indefinitely (about 1,000 rows a year). The source of truth for "already handled". |
| `reminder_twins` | Rounds that a merged reminder stands for | One row per twin of a merged reminder, written in the batch that creates the reminder: `twin_key` (the primary key) is the twin round's key, `reminder_key` the merged reminder's key. |
| `tip_overrides` | One-off tips | Set at runtime through `PUT /tips` without a deploy ([formatter.md](formatter.md#tips)). |
| `meta` | Operational facts, one value per key | See below. |

`meta` keys:

| Key | Content |
|---|---|
| `last_tick_at` | The time of the latest successful tick, the one whose batch committed. The next tick reads it to find the reminder windows that passed in between. |
| `last_fetch_at`, `last_fetch_source` | The time and source of the latest snapshot refresh. |
| `last_fetch_error` | Set when a refresh fails, removed when a refresh from clist succeeds. |
| `unlinked_contests` | The number of selected contests in the latest snapshot whose deadline is still ahead and that have no contest link. Set at each refresh, removed when the number is 0. |
| `last_wake_at`, `last_wake_error` | The time of the latest successful dispatch of `send.yml`, and the error of a failed one, removed by the next success. |
| `reminder_counts` | JSON `{queued, claimed, failed24h, expired24h}`, written by each tick in the same transaction as `last_tick_at`. A missing or malformed value reads as zeros. |
| `state_session`, `state_generation` | The newest `{session, generation}` of the sender's state that an acknowledgement has carried ([scheduler.md](scheduler.md#http-api)). |

The error keys hold only a code ([scheduler.md](scheduler.md#error-codes)), never upstream text. `/health` shows every key except `last_wake_at`, `state_session` and `state_generation`, and `/badge` derives its state from the same values ([scheduler.md](scheduler.md#http-api)).

### Reminder lifecycle

A reminder's `deadline_utc` is its start minus `minLeadMinutes` (10 minutes); after the deadline it is not worth sending.

```mermaid
stateDiagram-v2
  [*] --> queued: tick inside the window (start − 45 min to start − 10 min)
  [*] --> failed: tick inside the window, no contest link
  [*] --> expired: tick, window lay entirely since the previous tick (missed_window)
  queued --> claimed: sender claims (10-minute lease)
  claimed --> sent: ack "sent"
  claimed --> queued: ack "failed", attempts < 3
  claimed --> failed: ack "failed", attempts = 3
  claimed --> failed: ack "rejected"
  claimed --> claimed: lease expires, attempts < 3, and another run claims it
  claimed --> failed: lease expires, attempts = 3
  queued --> expired: deadline passes
  claimed --> expired: lease expires after the deadline
  expired --> sent: ack "sent" from the claim that was in flight
  sent --> [*]
  failed --> [*]
  expired --> [*]
```

The tick creates every row ([scheduler.md](scheduler.md#tick)), each with `INSERT … ON CONFLICT(key) DO NOTHING`, so a contest has at most one row:

- A due contest that has a contest link is queued with its rendered text.
- A due contest without one is created `failed`, with `last_error` `no_contest_link`, no text and no attempts: it can never be posted, and as a miss it is reported like any other.
- A selected contest without a row whose window lies entirely between two successful ticks, opening after the previous one (`last_tick_at`) and closing before the current one, is created `expired`, with `last_error` `missed_window`, no text and no attempts: no tick ran while it was due. A window that was open at either tick is left to that tick's queueing, so a contest is either due at a tick or missed, never both. The snapshot holds the contests of the last 24 hours, so the first tick after an outage records every window that lay entirely in it up to 24 hours back. Windows further back, and windows before the first tick ever, leave no row. A contest that a tick saw inside its window without selecting it also leaves no row: one that reached the snapshot only after that tick (listed on clist during a clist outage, or within the hour before its window), one that a rules change selected afterwards, and one whose link changed.
- A merged reminder ([formatter.md](formatter.md#selection)) has the key of its group's highest-numbered division, and the keys of the group's other rounds are its twins. It gets no row when a row exists for one of its twins, in any status. The batch that creates a merged reminder also records each twin in `reminder_twins`, and no contest gets a row when its key or one of its twins is in `reminder_twins`. So a round that has a row, or is a twin of one, never gets another row, whichever members a later snapshot lists with it. A division listed only after its group has a row gets no post while it is listed with a member of that group, and its own post if it is later listed alone: a missed post is preferred to a duplicate.

Only the Worker changes a row's status, in two places:

- **Acknowledgement** (`POST /outbox/ack`): the sender reports a status for each item it claimed; results from any other claim are ignored. `sent` marks the row sent. `failed` means a valid reminder was not delivered: the row returns to `queued` while attempts remain, and becomes `failed` after the last. `rejected` means the sender refused the text: the row becomes `failed` at once, since the same text would be refused again.
- **Sweep**: runs in every tick and at the start of every claim, in the same transaction as the claim. It expires `queued` rows past their deadline, expires `claimed` rows whose lease has run out after the deadline, and fails `claimed` rows whose lease has run out after the last attempt before the deadline, with `last_error` `lease expired after max attempts`.

`attempts` counts claims: it rises when a run claims the row, so a run that dies without acknowledging also uses one. Its row stays `claimed` with the stale lease, and the next claim takes it over once the lease has run out. A `claimed` row past its deadline is left alone until its lease runs out, so a run that is still sending can report `sent`.

`failed` and `expired` are terminal and count as misses ([How misses are reported](#how-misses-are-reported)).

| Column | Set when |
|---|---|
| `key`, `resource_id`, `href` | The tick creates the row: the reminder key, and the contest's platform id and href as clist or Codeforces gave them. |
| `text` | At creation: the rendered reminder, or empty for a `failed` or `expired` row. |
| `created_at` | The tick creates the row. |
| `start_utc`, `deadline_utc` | At creation: the contest start, and the start minus `minLeadMinutes`. |
| `claimed_at`, `claim_id` | A run claims it; cleared when a failed attempt returns it to `queued`. |
| `attempts` | Each claim. |
| `sent_at`, `message_id` | The `sent` acknowledgement; `message_id` is WhatsApp's message ID. |
| `last_error` | A `failed` or `rejected` acknowledgement, a lease that runs out after the last attempt, or `no_contest_link` or `missed_window` at creation; cleared by a `sent` acknowledgement. |
| `updated_at` | Every change; for a `failed` or `expired` row, the time it became so. |

A row holds the latest state, not every transition: a reminder that failed once and was then sent shows `sent` and two attempts. Each run's own timeline is in its GitHub Actions log, and `sent.json` records when the sender delivered each message.

### Bounded reads

`reminders` grows by every reminder ever queued, so no statement that runs on every tick, every send run or every public request reads the whole table. Each names the statuses it reads and bounds the deadline or update time it needs, so the status indexes serve them: `reminders_by_status (status, deadline_utc)` serves the pending check, the claim and the sweeps, and `reminders_by_status_updated (status, updated_at)` the counts of failed and expired reminders in the last 24 hours. An acknowledgement updates one row by its key, the stored sender state is read and written by its two `meta` keys, and the insert that queues a reminder or records a missed window looks up `reminders` rows by key and `reminder_twins` rows by `twin_key`, its primary key. These lookups hold whether or not the database has planner statistics, and no file in `worker/migrations` gathers statistics. `worker/test/rows-read.test.ts` runs each of these statements, and the read of `meta` behind `/health` and `/badge`, against a table of a few hundred past reminders of every final status, and against a table of a few hundred sent reminders with statistics gathered by `ANALYZE`, and requires each to read fewer than 20 rows.

## Secrets

Values never go into a repository or an issue.

- Worker secrets are set with `pnpm exec wrangler secret put <NAME>` in `worker/`, with the Cloudflare account logged in (`pnpm exec wrangler login`), and take effect at once. A secret changed in the Cloudflare dashboard takes effect once the Worker is deployed again. `wrangler.jsonc` lists every Worker secret under `secrets.required`.
- Secrets of the deployment repository are set with `gh secret set <NAME> --repo adityakotkar47/cp-reminders`. The next send run uses them.

Every token has one purpose and is compared in constant time.

| Secret | Stored in | Used for | Create or rotate |
|---|---|---|---|
| `CLIST_USERNAME`, `CLIST_API_KEY` | Worker | The clist API. | The clist.by account name and the API key from its settings. |
| `GH_TOKEN` | Worker | Dispatching `send.yml` ([scheduler.md](scheduler.md#workflow-dispatch)). | A fine-grained personal access token of @adityakotkar47: repository access only `adityakotkar47/cp-reminders`, permission Actions read and write. Editing a token's repository access keeps its value. A token that has expired or lost access shows as `dispatch failing` on the badge and an HTTP code such as `HTTP 401`, `403` or `404` in `/health`. |
| `TICK_TOKEN` | Worker | `POST /tick`. | A random value, such as `openssl rand -base64 32`. It also goes into the optional external scheduler ([scheduler.md](scheduler.md#optional-second-trigger)). |
| `ADMIN_TOKEN` | Worker | `GET /preview`, `PUT /tips`, `DELETE /tips`. | A random value, kept locally for those routes. |
| `SENDER_TOKEN` | Worker and deployment repository | `POST /outbox/claim`, `POST /outbox/ack`. | A random value, set to the same value in both places one right after the other, then checked with `gh workflow run send.yml --repo adityakotkar47/cp-reminders`; the run it starts must succeed (`gh run watch`). |
| `WORKER_URL` | Deployment repository | The Worker's base URL. | The Worker's `workers.dev` URL. |
| `AGE_IDENTITY` | Deployment repository | The post-quantum age identity that decrypts and encrypts the session ([sender.md](sender.md#state-files)). | Created by `wa keygen` ([sender.md](sender.md#commands)) and kept in a password manager, which holds the only readable copy, since GitHub secrets cannot be read back. To rotate it: set the secret, remove the linked device on the phone, pair again and push branch `state` ([sender.md](sender.md#pairing)). Send runs fail with "identity did not match any of the recipients" until the push, so rotate it when `/preview` shows nothing due soon. |
| `ANNOUNCE_JID` | Deployment repository | The only chat the sender may post to. | The Announcements group's JID ([sender.md](sender.md#announcements-jid)). |
| `CLOUDFLARE_API_TOKEN` | Deployment repository | `deploy.yml`. | An API token from Cloudflare's "Edit Cloudflare Workers" template with Account → D1 → Edit included, the Zone → Workers Routes permission removed (the Worker has no routes), account resources limited to the account that runs the Worker, and no IP address filtering. |
| `CLOUDFLARE_ACCOUNT_ID` | Deployment repository | `deploy.yml`. | The account ID shown by `pnpm exec wrangler whoami`. |

`TICK_TOKEN`, `ADMIN_TOKEN` and `SENDER_TOKEN` must all differ.

## Failure handling

| Failure | Effect | Handling |
|---|---|---|
| clist down or rate-limited | No fresh contest data | Codeforces fallback; contests already in the snapshot are still reminded. Shown by `/health` and a yellow badge. |
| Cron tick late or skipped | Reminder delayed, or missed when no tick runs during its window | A reminder stays sendable from 45 to 10 minutes before the start, so ticks can be up to 35 minutes late. The badge turns red after 15 minutes without a tick. The first tick after a longer gap records each selected contest whose window lay entirely in the gap as `expired` with `missed_window`, up to 24 hours back ([Reminder lifecycle](#reminder-lifecycle)). |
| Dispatch fails (GitHub error, revoked or wrong `GH_TOKEN`) | Sender not woken; no run starts, so GitHub sends no email | `last_wake_error` turns the badge red at once and `/health` shows its code, such as `HTTP 401`; the Worker's log and `POST /tick` show GitHub's full answer. `last_wake_at` stays unchanged, so every tick dispatches again until one succeeds. |
| Pending run cancelled by a later one | None | The outbox keeps the rows; the next run drains them. |
| Two runs at once | Prevented | Concurrency group `wa-session`. One live connection is also what WhatsApp expects of a device. |
| Sent, but the ack is lost | Risk of a duplicate | The next run finds the key in `sent.json` and acks it as sent without sending it again. If the deadline passes first, the row ends `expired` although the message was delivered; `sent.json` is the record of delivery. |
| Send not confirmed: the acknowledgement times out, or the connection drops or the run's context ends while the message may have been written | The message may or may not be in the group | It is not posted again, and the run fails, so GitHub emails the owner; post it only if the Announcements group lacks it ([sender.md](sender.md#drain)). |
| Text refused by the sender | That reminder is not posted | The sender acknowledges it as `rejected` and the run fails, so GitHub emails the owner. The Worker marks it `failed` at once, and the badge turns red. The job summary lists its key and reason but not its text, which must not be posted. The cause is a formatter change that breaks the contract, which the shared test data catches before release, or text that did not come from the formatter. |
| Daily limit reached | Further reminders are held back | The run fails, so GitHub emails the owner with their texts; later runs may send them ([sender.md](sender.md#content-checks)). |
| Deadline passes before the sender reaches a claimed reminder (a long jitter wait, a slow connection or slow sends before it) | The reminder is not posted | The run fails, so GitHub emails the owner with the text ([sender.md](sender.md#drain)). |
| A send run's state did not reach branch `state` (its Persist State job failed or did not run, or the run was cancelled before it) | The next run would start from older state: `sent.json` without the latest sends, an undercounted daily limit and a rolled-back WhatsApp session | The Worker refuses the next claim with `409`. The sender fails before connecting and claims nothing, so GitHub emails the owner. The queue is untouched. Recover as in [sender.md](sender.md#recovering-from-a-stale-state). |
| WhatsApp session logged out or removed | Nothing can be sent | The run fails, GitHub emails the owner, and the job summary lists the texts. Rows return to `queued` while attempts remain, and end `failed` after the third or `expired` at their deadline, whichever comes first. Pair again ([sender.md](sender.md#pairing)). |
| Contest rescheduled | Start time changes | Before its reminder is queued: the reminder follows the changed start. After: the key exists, so nothing more is sent and the posted time stands. |
| Placeholder contest name | Generic name posted | The snapshot refreshes hourly, so names are usually final by the time a reminder is due. |
| Contest name that cannot be made valid free text | `<Platform> contest` posted as the name | The Worker logs it; the reminder is sent as usual. |
| Upcoming selected contest without a contest link | Its reminder will be missed | `/health` shows `unlinkedContests` and the badge turns yellow while the contest is still ahead. No email is sent, since no send run fails. Teach the formatter the link shape ([formatter.md](formatter.md#contest-links)) and release it before the contest is due. |
| Due contest without a contest link | That reminder is not posted | The tick creates its row as `failed` with `no_contest_link`, and the badge turns red. Post the reminder by hand if it matters. |
| Spare number banned | No reminders | The owner's main number owns the community; pair another number and make it admin. |

### How misses are reported

`failed` and `expired` rows appear in `/health` and turn the badge red for 24 hours ([scheduler.md](scheduler.md#status-badge)). A miss inside a send run also fails the workflow run, and GitHub emails the owner; the job summary holds the text of every valid unsent reminder ([sender.md](sender.md#public-output)).

| Miss | Badge and `/health` | Email from GitHub | Text to post by hand |
|---|---|---|---|
| A send run fails while sending (send error, logged out, daily limit, deadline passed) | Red at the next tick after the row ends `failed` or `expired` | Yes, about the failed run | In the job summary |
| A send run ends with a send not confirmed | None: the row ends `sent` | Yes, about the failed run | In the job summary, to post only if the group lacks it |
| The sender refuses a text | Red at the next tick | Yes, about the failed run | Not shown: the text must not be posted |
| A send run fails to claim (`SENDER_TOKEN` differs, wrong `WORKER_URL`, the Worker answers with an error such as 1027 or 500) | Red at the next tick after the rows expire | Yes, about the failed run | Not in the summary, since nothing was claimed |
| A send run fails after acknowledging (the session cannot be released) or is stopped by its job timeout | As for the outcome of its rows | Yes, about the failed run | No job summary is written |
| A reminder expires before any send run claims it (the sender is never woken, for example while dispatch fails) | Red (`dispatch failing` while dispatch fails, then `N missed in 24h`) | No | No; the Worker logs nothing for it |
| A due contest has no contest link | Red; yellow beforehand while it is ahead | No | No; the Worker logs `no contest link: <key>` |
| A contest's 45-to-10-minute window lies entirely between two successful ticks (the Worker is down or out of quota) | Red while ticks are missing, or a shields.io error badge while the Worker is down or out of quota; then red once the next successful tick records the miss as `expired` with `missed_window`, for windows up to 24 hours back. Windows further back leave no trace | No | No; the Worker logs `missed reminder window: <key>` |
| A tick runs inside a contest's window but does not select it ([Reminder lifecycle](#reminder-lifecycle)) | Green | No | No |
| A reminder is acknowledged as `sent` without being posted (`SENDER_TOKEN` misused, [Decisions and trade-offs](#decisions-and-trade-offs)) | Green | No | No |

The badge's counts are those of the last tick, at most 5 minutes old, and the badge image is cached for up to 10 minutes ([scheduler.md](scheduler.md#status-badge)). A miss can therefore take up to about 15 minutes to turn the badge red, and the badge can stay green for about 10 minutes after an outage begins.

## Capacity

| Resource | Use per day | Free limit |
|---|---|---|
| Worker requests | 288 cron ticks, plus sender and badge requests | 100,000 |
| Worker CPU per tick | Parsing about 30 contests and rendering a few messages; fetches and SQL are I/O, not CPU | 10 ms |
| D1 rows written | About 24 snapshot refreshes, a few reminder transitions, 288 tick timestamps and stored counts | 100,000 |
| D1 rows read | Each tick reads the one `contest_snapshot` row, `last_tick_at` and `last_wake_at` by their keys, `tip_overrides` when a reminder is due, and through the status indexes only the reminders it counts or changes, plus the rows its inserts touch by key, and the `reminder_twins` rows by `twin_key`: a few thousand a day, independent of how many reminders the table keeps ([Bounded reads](#bounded-reads)). Each `/health` or `/badge` request reads the `meta` table only, about ten rows. | 5,000,000 |
| clist requests | At most 24 | 10 a minute |
| GitHub Actions | 1–4 send runs of under a minute each, plus a deploy per release | Unlimited minutes on standard runners for public repositories |

## Alternative host

The outbox API does not depend on GitHub Actions. A sender with a polling loop, running permanently on an always-free VM such as Oracle Cloud's, could call `/outbox/claim` every minute instead of being woken by a dispatch; the Worker, data model and API would stay the same. The sender has no polling mode.

## References

1. Cloudflare Workers limits: https://developers.cloudflare.com/workers/platform/limits/
2. D1 pricing and limits: https://developers.cloudflare.com/d1/platform/pricing/, https://developers.cloudflare.com/d1/platform/limits/
3. GitHub Actions concurrency: https://docs.github.com/en/actions/writing-workflows/choosing-what-your-workflow-does/control-the-concurrency-of-workflows-and-jobs
4. D1 `batch()`: https://developers.cloudflare.com/d1/worker-api/d1-database/
5. How KV works: https://developers.cloudflare.com/kv/concepts/how-kv-works/
6. D1 SQL statements: https://developers.cloudflare.com/d1/sql-api/sql-statements/
