# cp-reminders

[![CI](https://github.com/mitaoe/cp-reminders/actions/workflows/ci.yml/badge.svg)](https://github.com/mitaoe/cp-reminders/actions/workflows/ci.yml)
[![bot](https://img.shields.io/endpoint?url=https%3A%2F%2Fcp-reminders.c122.workers.dev%2Fbadge&logo=cloudflare&logoColor=959da5)](https://cp-reminders.c122.workers.dev/health)

Posts a reminder for every selected Codeforces, CodeChef, LeetCode and AtCoder contest into the Announcements group of the CP community's WhatsApp Community, 45 minutes before it starts.

```
🚨 Contest Reminder 🚨

📍 Platform: LeetCode
🏆 Contest Name: Weekly Contest 527
🕒 Timing: 8:00 AM
⏳ Duration: 1:30 hours
🔗 Contest Link: https://leetcode.com/contest/weekly-contest-527/

📌 Tip: morning contests build discipline
```

## How it works

- A **Cloudflare Worker** ticks every 5 minutes. It keeps an hourly snapshot of contests from [clist.by](https://clist.by), with the Codeforces API as fallback, queues each reminder in D1 when it becomes due, and wakes the sender.
- A **GitHub Actions** job runs the **Go sender**, a WhatsApp linked device on a dedicated number. It claims the queued reminders and posts them to the Announcements group and nowhere else, only in the agreed reminder format and at most 8 in any 24 hours.
- Everything runs on free tiers. The CI badge shows the checks; the bot badge shows the bot's live health ([states](docs/scheduler.md#status-badge)).

The code lives in [mitaoe/cp-reminders](https://github.com/mitaoe/cp-reminders), which has no secrets. The bot runs from the fork [adityakotkar47/cp-reminders](https://github.com/adityakotkar47/cp-reminders), which holds the secrets and the sender's state ([architecture.md](docs/architecture.md#repositories)).

## Repository

| Path | Contents |
|---|---|
| `worker/` | Cloudflare Worker: scheduling, contest selection and formatting, outbox API, health and badge ([scheduler.md](docs/scheduler.md)). |
| `worker/config/` | Which contests get reminders, lead times and tips ([formatter.md](docs/formatter.md)). |
| `sender/` | Go WhatsApp sender ([sender.md](docs/sender.md)). |
| `testdata/` | Test data shared by the Worker and the sender ([reminder-format.md](docs/reminder-format.md#shared-test-data)). |
| `.github/workflows/` | `send.yml` drains the outbox; `deploy.yml` deploys the Worker; `ci.yml` runs the checks; `stale.yml` marks and closes inactive issues and pull requests ([workflow.md](docs/workflow.md)). |
| `.github/dependabot.yml` | Weekly version updates ([workflow.md](docs/workflow.md#dependabot)). |
| `docs/` | Design and operation. |
| `docs/research/` | The findings behind the design. |
| `docs/pfp/` | The sender's WhatsApp profile picture: `crewmates.svg` is the source, `crewmates.png` the 640×640 image set on the account. |

## Documentation

- [Architecture](docs/architecture.md): requirements, design decisions and trade-offs, data model, secrets, failure handling and how misses are reported.
- [Reminder format](docs/reminder-format.md): the exact text the bot may post, shared by the formatter and the sender.
- [Formatter](docs/formatter.md): contest selection, contest names and links, and tips.
- [Scheduler](docs/scheduler.md): the Worker's tick, routes, status badge, deployment and development.
- [Sender](docs/sender.md): commands, drain steps, state files, pairing, troubleshooting and recovery.
- [Workflows](docs/workflow.md): `send.yml`, `deploy.yml`, `ci.yml`, `stale.yml` and Dependabot.
- [Research](docs/research/report.md): the findings behind the design.
- [Contributing](CONTRIBUTING.md): what is accepted, the development rules, checks and releases.

## Common tasks

| Task | How |
|---|---|
| See upcoming reminders | `GET /preview` ([scheduler.md](docs/scheduler.md#http-api)). |
| Set or suppress a tip for one contest | `PUT /tips` ([scheduler.md](docs/scheduler.md#http-api)). |
| Change which contests are posted, or the standard tips | Edit `worker/config/` ([formatter.md](docs/formatter.md)), regenerate `testdata/reminders.json` ([reminder-format.md](docs/reminder-format.md#shared-test-data)), and release it. |
| Release a change | Merge it in `mitaoe/cp-reminders`, check the compare view, then Sync fork ([CONTRIBUTING.md](CONTRIBUTING.md#releasing)). |
| A reminder was missed | See [How misses are reported](docs/architecture.md#how-misses-are-reported). A failed send run's job summary holds the texts to post by hand, except texts the sender refused. |
| The sender refused a text | Do not post it by hand; see [Troubleshooting](docs/sender.md#troubleshooting). |
| A send run failed with `stale state` | [Recovering from a stale state](docs/sender.md#recovering-from-a-stale-state). |
| The sender is logged out | Pair again ([sender.md](docs/sender.md#pairing)). |
| Keep the session alive | Open WhatsApp on the sender's phone at least every 14 days ([sender.md](docs/sender.md#pairing)). |
| Post to a different community | [Announcements JID](docs/sender.md#announcements-jid). |
| Create or rotate a secret | [Secrets](docs/architecture.md#secrets). |
| Add a second trigger | Optional: an external scheduler calling `POST /tick` every 5 minutes ([scheduler.md](docs/scheduler.md#optional-second-trigger)). |
| Run the checks | [CONTRIBUTING.md](CONTRIBUTING.md#checks). |
