# GitHub Actions workflows

`.github/workflows/` holds four workflows. Their actions are pinned as [CONTRIBUTING.md](../CONTRIBUTING.md#workflows) requires.

## Where they run

The same files exist in `mitaoe/cp-reminders` and in its fork, the deployment repository ([architecture.md](architecture.md#repositories)).

| File | Workflow | Jobs (id: name) | Runs in | Condition |
|---|---|---|---|---|
| `ci.yml` | CI | `worker`: Worker Type Check and Tests; `sender`: Sender Vet and Tests | Every repository | Always |
| `send.yml` | Send Reminders | `drain`: Drain Outbox; `persist`: Persist State | The deployment repository only | The repository variable `BOT_DEPLOYMENT` is `true` |
| `deploy.yml` | Deploy Worker | `check`: Type Check and Tests; `deploy`: Deploy to Cloudflare | The deployment repository only | The repository variable `BOT_DEPLOYMENT` is `true` |
| `stale.yml` | Close Stale Issues and PRs | `stale`: Mark and Close Stale | Every repository except the deployment repository | The repository variable `BOT_DEPLOYMENT` is not `true` |

The Worker dispatches `send.yml` and the README's CI badge points at `ci.yml`, both by file name; renaming a workflow changes only the badge's label.

Every job of the two bot workflows checks the variable, so in any other repository, including `mitaoe/cp-reminders` and contributors' forks, those jobs are skipped rather than failing for want of secrets. Which repository runs the bot is therefore a repository setting, not a name in the code. `stale.yml` checks the same variable the other way round, so it manages the issues and pull requests of `mitaoe/cp-reminders` and does not run in the deployment repository, which has no issues and receives its changes by Sync fork. Workflows in a fork run only after Actions is enabled in its Actions tab ([forks](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/enabling-features-for-your-repository/managing-github-actions-settings-for-a-repository)).

## send.yml: drain the outbox

The Worker starts `send.yml` through `workflow_dispatch` with no inputs ([scheduler.md](scheduler.md#workflow-dispatch)); it has no other trigger. Because every run drains the whole outbox, an extra or a missing wake-up does no harm. With no `schedule` trigger, GitHub's 60-day inactivity rule, which applies to scheduled workflows, does not disable it ([disabling a workflow](https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-workflow-runs/disabling-and-enabling-a-workflow)).

It has two jobs, so that the token that can write to the repository never shares a runner with the sender and its dependencies:

| Job | Permissions | Runs |
|---|---|---|
| `drain` (Drain Outbox) | `contents: read` | The sender, with its secrets. |
| `persist` (Persist State), `needs: drain` | `contents: write` | No repository code: a pinned artifact action and `git`, pushing only `refs/heads/state`. |

What `drain` hands to `persist` is untrusted: the artifact's contents and the outputs `changed` and `state-sha`. `persist` uses only the bytes of three regular files from the artifact and a value of `state-sha` that is a commit ID; the artifact never becomes part of a git directory, and git runs without system or global configuration and without hooks. Code in `drain` can therefore choose what branch `state` holds, which it can already do with `AGE_IDENTITY`, but cannot obtain a token that writes `main`. It can also write Actions cache entries in the `main` scope, which `drain`, both jobs of `ci.yml` and the `check` job of `deploy.yml` restore; none of them holds the write token or the Cloudflare token, and the `deploy` job restores no cache.

| Aspect | Setting | Reason |
|---|---|---|
| Concurrency | `group: wa-session`, `cancel-in-progress: false` | WhatsApp allows one live connection per session and the keys rotate on every connection, so runs are serialised, both jobs included. A running workflow is never cancelled, and at most one run waits as pending; a later pending run takes its place ([concurrency](https://docs.github.com/en/actions/writing-workflows/choosing-what-your-workflow-does/control-the-concurrency-of-workflows-and-jobs)). |
| Permissions | `{}` for the workflow, then per job as above | Each job gets only what it uses. |
| Timeout | `drain` 6 minutes, `persist` 5 minutes | The sender's own limit is 4 minutes, including up to 90 seconds of jitter ([sender.md](sender.md#commands)). |
| Checkout | `main` with `persist-credentials: false` | No token remains in `.git/config` while the sender runs. |
| Secrets | `WORKER_URL`, `SENDER_TOKEN`, `AGE_IDENTITY` and `ANNOUNCE_JID`, passed to the drain step through `env:` | Expressions appear only in `env:` and `with:`, never inside a script ([architecture.md](architecture.md#secrets)). |

`drain` steps:

1. **Check out main.**
2. **Fetch state branch.** Initialises `./state` as a repository on branch `state` and fetches branch `state` at depth 1, with an `http.extraheader` built from `github.token` for that command only. The step fails the job with `could not fetch branch state` when the fetch fails, whether the branch does not exist or GitHub cannot be reached, so the sender never runs on an empty state. The fetched commit is the job output `state-sha`.
3. **Set up Go** from `sender/go.mod`, with the module cache keyed on `sender/go.sum`.
4. **Drain the outbox.** `go run ./cmd/wa drain --state "$GITHUB_WORKSPACE/state"` in `sender/`, which is its own module (`cp-reminders/sender`) ([sender.md](sender.md#drain)). On failure the sender writes the job summary, and GitHub emails the owner about the failed run.
5. **Detect state changes** (`if: always()`, because the keys rotate even when the drain fails): the job output `changed` is `true` when `session.db.age`, `sent.json` or `state.json` differs from the fetched commit.
6. **Upload state** when changed: exactly those three files, as artifact `state` kept for one day.

`persist` runs after `drain`, whatever its result, when `BOT_DEPLOYMENT` is `true` and `changed` is `true`:

1. **Download state** into `$RUNNER_TEMP/artifact`.
2. **Push state branch.** Checks that `state-sha` is a 40-character commit ID; creates a repository in `$RUNNER_TEMP/repo` before reading the artifact; copies `session.db.age`, `sent.json` and `state.json` into it if they are regular files, and fails on a symlink, a directory or any other kind of file; commits them as a single commit by `github-actions[bot]`; and runs `git push --force-with-lease="refs/heads/state:$STATE_SHA" origin HEAD:refs/heads/state`. The allowlist keeps a plaintext `session.db` out of the repository, the single commit keeps the repository from growing, and the lease rejects the push if the branch moved since the fetch.

### Re-running Persist State

If `persist` fails, its artifact is kept for a day: open the failed `persist` job and choose "Re-run this job", which reuses `drain`'s outputs and artifact. "Re-run failed jobs" or "Re-run all jobs" would run `drain` again, whenever it failed too, with the session from before the run, whose keys have rotated since. While the push is missing, the next run is refused at its claim as `stale state`, and re-running this job inside the day is the first way out ([sender.md](sender.md#recovering-from-a-stale-state)).

## deploy.yml: deploy the Worker

Runs on a push to `main` that changes `worker/`, the workspace files (`package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`) or `deploy.yml` itself, which in the deployment repository means a Sync fork that brings in such a change ([CONTRIBUTING.md](../CONTRIBUTING.md#releasing)). It can also be started by hand (`workflow_dispatch`).

| Aspect | Setting | Reason |
|---|---|---|
| Concurrency | `group: deploy-worker`, `cancel-in-progress: false` | Deploys run one at a time and in order. |
| Permissions | `contents: read` | It only reads the code. |
| Jobs | `check`, then `deploy` (`needs: check`), each on its own runner, each with a 10-minute timeout | The typecheck and the tests, which run the test framework and the repository's test code, never run on the runner that receives the Cloudflare token. |
| Secrets | `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID` in the `env:` of the schema and deploy steps of `deploy` | Wrangler reads both from the environment ([system environment variables](https://developers.cloudflare.com/workers/wrangler/system-environment-variables/)). Wrangler and the packages it loads necessarily run with the token. |
| Cache | `check` sets up with [`pnpm/setup`](https://github.com/pnpm/setup), which restores and saves the pnpm store and its lockfile-verification cache. `deploy` restores no Actions cache. | No Actions cache entry, which any job on `main` can write, reaches the runner that receives the token. |
| Toolchain in `deploy` | Node 26, selected by [`actions/setup-node`](https://github.com/actions/setup-node) with `package-manager-cache: false` and no `cache` input: it uses the runner image's tool cache when that holds Node 26, and otherwise downloads the Node.js build GitHub publishes in [`actions/node-versions`](https://github.com/actions/node-versions). pnpm from the registry, checked against `pnpm-lock.yaml`: the step reads the version from the root `packageManager` field, downloads `pnpm` and `@pnpm/exe.linux-x64` at that version, compares each tarball's SHA-512 with the integrity the lockfile records for it, and fails on a missing or different hash. It places the native binary from `@pnpm/exe.linux-x64` under the wrapper's four bin names (`pnpm`, `pn`, `pnpx`, `pnx`), as the wrapper's install script would, without running any package script, and checks that `pnpm --version` prints the expected version. The workspace is installed with `pnpm install --frozen-lockfile`. | pnpm runs with the token, so it is trusted only as far as the hashes committed in the repository, and every dependency is checked against the lockfile as well. The `check` job's Node 26 patch release can differ from the one `deploy` runs. |

Jobs:

1. `check`, in `worker/`: `pnpm run typecheck` and `pnpm test`, so a change that fails the checks is never deployed.
2. `deploy`: set up Node and pnpm and install the workspace as above, then, in `worker/`, apply the pending schema files of `worker/migrations` to the production D1 database (`pnpm run db:migrate:remote`) and deploy with `pnpm run deploy --message "$GITHUB_SHA"`, which keeps the Worker's stored secrets.

## ci.yml: checks

Runs on every push and pull request, with `contents: read` and a concurrency group that cancels older runs for the same ref. Each job has a 10-minute timeout. It uses no secrets, so it runs the same for pull requests from forks.

| Job | Steps |
|---|---|
| `worker` | [`pnpm/setup`](https://github.com/pnpm/setup) installs Node 26, the pnpm version in the root `packageManager` field, and the workspace; then `pnpm --filter cp-reminders-worker typecheck` and `pnpm --filter cp-reminders-worker test`. |
| `sender` | `go vet ./...` and `go test ./...` in `sender/`, with Go from `sender/go.mod`. |

The root `package.json` contains only `name`, `private` and `packageManager`: `pnpm/setup` takes the pnpm version from it and runs `pnpm install` when a `package.json` is present. `packageManager` must have the form `pnpm@x.y.z`, with no hash suffix, and `devEngines.packageManager` must not be set: the `deploy` job of `deploy.yml` accepts nothing else, and it finds that version's hashes in the first document of `pnpm-lock.yaml`.

## stale.yml: stale issues and pull requests

Runs every Monday and Thursday at 00:00 UTC and by hand (`workflow_dispatch`), through [`actions/stale`](https://github.com/actions/stale), and applies the policy in [CONTRIBUTING.md](../CONTRIBUTING.md#stale-issues-and-pull-requests). The workflow has no permissions; its job has `issues: write` and `pull-requests: write`. A run makes at most 100 API operations.

## Dependabot

`.github/dependabot.yml` checks every Saturday at 06:00 India Standard Time (`Asia/Kolkata`) for updates to:

| Ecosystem | Directory | Covers |
|---|---|---|
| `npm` | `/`, the root of the pnpm workspace | The direct dependencies in `worker/package.json`, with `pnpm-lock.yaml` updated to match. |
| `gomod` | `/sender` | The tagged direct requirements of the sender's Go module, within their major version. |
| `github-actions` | `/` | The actions in `.github/workflows/`, updating each SHA pin and its release comment. |

Minor and patch updates are grouped into one pull request per ecosystem, and every GitHub Actions update into one. A major npm update gets its own pull request, except for `@types/node`, whose major updates are ignored ([CONTRIBUTING.md](../CONTRIBUTING.md#dependencies)); its minor and patch updates arrive in the grouped npm pull request. `commit-message` sets the prefix `chore` with the dependency type as its scope, so titles take the form `chore(deps): …`, or `chore(deps-dev): …` for development dependencies. Dependabot's pull requests run `ci.yml` like any other, and reach the deployment repository only through a release.

Version updates do not run in the deployment repository: a fork runs them only after Dependabot is enabled on it ([forks](https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/secure-your-dependencies/configure-version-updates#enabling-version-updates-on-forks)).

What it does not cover:

- **Alerts and security updates for the Worker.** `pnpm-lock.yaml` consists of two YAML documents, the format pnpm 12 writes when the pnpm version is pinned, and GitHub's dependency graph does not read such a lockfile ([dependency graph](https://docs.github.com/en/code-security/reference/supply-chain-security/dependency-graph-supported-package-ecosystems), [supported ecosystems](https://docs.github.com/en/code-security/reference/supply-chain-security/supported-ecosystems-and-repositories#pnpm)). GitHub therefore creates no Dependabot alerts or security updates for the Worker's npm dependencies, and version updates cover the direct dependencies only.
- **Untagged, indirect and next-major Go modules.** Version updates do not change a module required at a pseudo-version, such as `go.mau.fi/whatsmeow`, which has no tagged releases; do not update a module marked `// indirect` on its own; and do not move a module to its next major version, which is a different module path ([major version suffixes](https://go.dev/ref/mod#major-version-suffixes)). These follow [CONTRIBUTING.md](../CONTRIBUTING.md#dependencies).
