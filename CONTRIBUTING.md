# Contributing

Thank you for your interest in cp-reminders.

cp-reminders is an experiment, and it may be kept or scrapped depending on how it goes. It does not accept outside contributions, whether issues or pull requests.

The one exception is the bot misbehaving, for example posting a wrong or duplicate reminder or missing a contest: you are welcome to open an issue saying what happened and when.

If you would like to contribute to MITAoE projects, [mitaoe/pyqs](https://github.com/mitaoe/pyqs) and [mitaoe/notes](https://github.com/mitaoe/notes) welcome contributions.

## Stale issues and pull requests

Issues and pull requests with no activity for 7 days are labelled `stale` and closed 30 days later; a comment removes the label at the next run. Items labelled `pinned`, `security`, `help wanted` or `good first issue` are never marked or closed, and neither are pull requests labelled `dependencies`, which Dependabot puts on its own, since closing a Dependabot pull request makes Dependabot skip that release. If one of these labels is put on an item that is already `stale`, the `stale` label stays until it is removed by hand. `stale.yml` applies this policy ([workflow.md](docs/workflow.md#staleyml-stale-issues-and-pull-requests)).

## Development rules

These rules apply to every change to the repository.

### Design and tests

- Design first. A change to the system's design or data model is written into `docs/` before the code, with the interfaces settled, so the Worker and the sender share one model.
- Strict test-driven development: write a failing test, see it fail, write the least code that passes it, then refactor.

### Code and docs

- No code comments, including Go doc comments on exported identifiers. The only comments in the repository are the release tags of pinned actions ([Workflows](#workflows)) and the `// indirect` markers that `go mod` writes in `sender/go.mod`. Explanations go in `docs/`.
- The docs describe how the system works, never how it came to be; commit messages hold the history. Each fact lives on one page, and the other pages link to it.
- Docs name secrets and steps, never their values.
- A repository, organisation or account name that a setting can carry stays out of the code. The Go module is `cp-reminders/sender`, and the workflows check the repository variable `BOT_DEPLOYMENT`.

### Pull requests

- One concern per issue and one concern per pull request. A pull request closes several issues only when they are the same change.
- Pull requests are squash-merged once CI passes. The squashed commit is the only commit on `main` for that change, and its subject is the pull request's title followed by ` (#N)`, so the title has the form `type(scope): description`, with one accurate type and always a scope, and the change can be reverted cleanly.

### Files managed by tools

These files change only through their tool, never by hand:

| File | Tool |
|---|---|
| `sender/go.mod`, `sender/go.sum` | `go get`, `go mod tidy`, `go mod edit` |
| `package.json` and `worker/package.json` dependencies and fields, `pnpm-lock.yaml`, `pnpm-workspace.yaml` | `pnpm add`, `pnpm remove`, `pnpm update`, `pnpm pkg`, `pnpm config` |
| `worker/worker-configuration.d.ts` (not committed) | `pnpm run types` in `worker/` ([scheduler.md](docs/scheduler.md#development)) |
| `testdata/reminders.json` | `pnpm --filter cp-reminders-worker run contract` ([reminder-format.md](docs/reminder-format.md#shared-test-data)) |

### Dependencies

Dependabot proposes most updates ([workflow.md](docs/workflow.md#dependabot)). The rest follow these rules:

- A Go module marked `// indirect` moves only when a direct update needs it.
- `modernc.org/libc` stays at the exact version in `modernc.org/sqlite`'s own `go.mod`, because modernc.org/sqlite's documentation requires that version. `modernc.org/memory` stays at the version that `modernc.org/sqlite`'s `go.mod` requires.
- A module that Dependabot does not update, one required at a pseudo-version such as `go.mau.fi/whatsmeow` or one moving to its next major version, is updated with `go get` in `sender/` followed by `go mod tidy`.
- The major version of `@types/node` matches the Node major that `ci.yml` and `deploy.yml` run the tooling on, Node 26, and is raised together with it.

### Workflows

Every action in `.github/workflows/` is pinned to a full commit SHA, with its release tag in a trailing comment, such as `actions/checkout@<sha> # v7.0.1`. Dependabot updates the SHA and the comment together.

## Checks

CI runs these on every push and pull request ([workflow.md](docs/workflow.md#ciyml-checks)); run them from the repository root before opening a pull request:

```sh
pnpm install
pnpm --filter cp-reminders-worker typecheck
pnpm --filter cp-reminders-worker test
go -C sender vet ./...
go -C sender test ./...
```

## Releasing

A release is a **Sync fork** of the deployment repository ([architecture.md](docs/architecture.md#repositories)), with the button on GitHub or `gh repo sync adityakotkar47/cp-reminders --branch main`. It brings over whatever is on `mitaoe/cp-reminders` `main` at that moment, so:

1. Merge the change in `mitaoe/cp-reminders`.
2. Check the [compare view](https://github.com/adityakotkar47/cp-reminders/compare/main...mitaoe:cp-reminders:main) just before syncing, with collapsed files such as `pnpm-lock.yaml` expanded. For a large difference, `git fetch origin && git fetch upstream && git diff origin/main upstream/main`, in a clone with the fork as `origin` and `mitaoe/cp-reminders` as `upstream`, shows the same.
3. Sync fork.

Every workflow on the fork can read the bot's secrets ([architecture.md](docs/architecture.md#repositories)), so the check covers every changed file. `deploy.yml` deploys the Worker when the release touches its files ([workflow.md](docs/workflow.md#deployyml-deploy-the-worker)), and the next send run builds the sender from the synced `main`. A release leaves branch `state` untouched.
