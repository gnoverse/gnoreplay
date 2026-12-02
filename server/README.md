# gnoreplay-server

Replays gno.land mainnet's blocks since its last hardfork, from the state the chain had at the halt, with the binary of each pushed commit and each PR on `gnolang/gno` and `gnolang/gno-fixes`, and lists every tx whose result would change.

**It only reads from GitHub.** It polls instead of receiving webhooks, and its access token only needs read permissions; the GitHub client refuses any request other than a read, whatever the token allows. Results are published on the server's own pages, nowhere else:

| Page | Shows |
|---|---|
| `/` | what this is, the tracked branches' latest results, what is running and queued, the latest results |
| `/<owner>/<repo>/pull/<n>` | a PR's replays, and its latest result in full (the same path as on GitHub) |
| `/<owner>/<repo>/tree/<branch>` | the same for a branch |
| `/jobs/<id>` | one replay: what diverges, transaction by transaction |
| `/reports/<id>` | its full JSON report, while kept (the newest 1 GiB, gzipped) |
| `/search?q=` | finds replays by PR number, branch, commit, PR title or GitHub URL (the search box on every page) |
| `/queue` | pending replays, as JSON |

A push *diverges* when a tx result or a block differs from the chain's; a PR, only when it would change one compared to its base branch (divergences the base has too are inherited, not the PR's). Gas-only changes don't count, but their number is shown. Times are shown in the reader's time zone.

## How a job runs

1. Every `github.poll_interval`, the poller reads the head of each tracked branch and the open PRs of each tracked repo, and enqueues a replay for each new head: a push to a branch, a new PR, or a push to a PR. A PR none of whose changed files can affect the node is recorded as *skipped* instead ([`skip.go`](skip.go): documentation, tests, CI, examples, and tools neither the node nor the replay links; anything under `gnovm/stdlibs/` counts, tests and READMEs included, as stdlibs are loaded into the state whole). Pushes to branches, and replays queued with `enqueue`, always run.
2. A worker fetches the commit into a bare mirror (with the token, so private repos work), and extracts it. For a PR, that is GitHub's test merge of the PR into its base branch (what CI tests), so that what the PR's branch lacks from its base doesn't show as divergences; when there is none (a conflict, or GitHub hasn't computed it within a minute), the PR's head, and its page says so.
3. It copies [`gnoreplay/`](../gnoreplay/) into the checkout at `contribs/gnoreplay` and builds it there, so the replay runs that commit's application code.
4. It copies the golden chain data (blockstore + state DBs, via reflinks) and the checkpoint (the application's and tm2's DBs at the last hardfork height) into the job dir, and runs the replay with `--resume` and `GNOROOT` set to the checkout (stdlibs are read from disk at runtime): it starts from the checkpoint and replays the golden copy's blocks after it.
5. The report's diffs are classified against the replay of the commit it was based on (for a PR: the test merge's first parent, the base branch's commit it was merged into), when that replay has finished; until then, against the latest completed replay of the base branch, and the page says so. When that commit's replay finishes, the PR's replays merged into it are compared again. Only a replay that covered the same heights is a baseline: one from before checkpoints (from block 1) is none for a replay from a checkpoint, whose diffs it would turn into fixed or new ones. A push is compared with the branch's previous commit:
   - **new** — diverges here, not on the base
   - **inherited** — diverges on the base too (on a push's page: *already in* the previous commit)
   - **fixed** — diverges on the base, not here
6. The result is stored: `/jobs/<id>` lists the new divergences first, then, for a push, those already in the previous commit, then the fixed ones.

On its first pass over a repo, the poller only records PRs that are already open (replaying the backlog would take days); branches are replayed, as the baselines PRs are compared against. To replay an older PR, or re-run anything:

```bash
gnoreplay-server -config config.toml enqueue gnolang/gno 1234     # a PR
gnoreplay-server -config config.toml enqueue gnolang/gno master   # a branch
```

A running server picks the job up from the shared queue.

When the rendering of results changes, render finished jobs' pages again (all of them, or the given ones):

```bash
gnoreplay-server -config config.toml rerender [job-id...]
```

## Queue

Persisted in SQLite (`<data_dir>/jobs.db`), so it survives restarts, and pushes made while the server was down are seen on its first poll. A restart doesn't lose running replays either: a stopping server leaves jobs on worker machines running, and the next process resumes them (each job's token hash and start time are in the `sessions` table, its files in its job dir, and workers retry their uploads for a few minutes). Jobs interrupted any other way, or whose machine is gone, run again.

Priority, highest first (the `rules` config; these are the defaults):

1. Commits on `gnolang/gno` `chain/mainnet`
2. PRs to `chain/mainnet`
3. Commits on `gnolang/gno` `master`
4. Commits on `gnolang/gno-fixes` `develop`
5. PRs to `master`
6. PRs to `gno-fixes`, into any branch (`branch = "*"`). A PR into a branch whose commits aren't replayed has no baseline: all its diffs are listed as new.

Within a level, jobs run in arrival order. A new push to the same branch or PR supersedes the queued or running job for it, so bursts of pushes don't pile up; closing a PR cancels its job. Jobs are not preempted by higher-priority arrivals.

## Deployment

Replays run in one of two places:

- **On worker machines** (`[hetzner]` in the config): each replay runs on a Hetzner Cloud server of its own, reinstalled from scratch for it; the server is the sandbox. A worker that finished its replay runs the next one, and one left idle is deleted at the end of its billing hour (Hetzner bills started hours). The coordinator only needs 2 GB of RAM, and disk for the reports (gzipped, the oldest past 1 GiB deleted). Step by step: [`deploy/README.md`](../deploy/README.md), config: [`config.hetzner.example.toml`](config.hetzner.example.toml).
- **On the server's own box**, in local sandboxes (`config.example.toml`): one bigger machine with KVM, described below.

What the box needs in both cases (except where noted):

- **The checkpoint**: the state replays resume from, at the chain's last hardfork height: `gnolang.db`, `state.db` and `checkpoint.json` in `chain.checkpoint_dir`. A hardfork can leave a release that cannot replay what came before it (mainnet's v1.8.0 refuses transactions earlier blocks hold), so the release that ran the chain up to the halt replays it once, from genesis, and `scripts/make-checkpoint.sh` keeps what it leaves (see its header, and [`deploy/README.md`](../deploy/README.md)). The golden copy's snapshot must be past its height.
- **The golden copy**: a recent `blockstore.db` and `state.db` of a mainnet node. Every node stores per-height tx results in `state.db`: these are what replays are compared against. `scripts/fetch-golden.sh` (timer, every 12h) downloads them from the newest snapshot on snapshots.gno.land, checks its sha256 and atomically repoints `golden`.
- **Or a reference node** of the box's own: a non-validator `gnoland` node on the mainnet binary, syncing continuously (see `misc/deployments/mainnet.gno.land/VALIDATOR.md`; its governance halts stop it during the initial sync — restart it each time). `scripts/refresh-golden.sh` then makes the golden copy: it stops the node, reflinks its two DBs into a new snapshot, restarts it and repoints `golden`. Use XFS or btrfs so copies are instant and free.
- **The server**: `go build` in this directory. It runs on the host (not in a container), with git. In local mode it also needs [microsandbox](https://microsandbox.dev) (`msb`, which needs KVM) for the job sandboxes in the example config, and 9 GB of RAM per concurrent replay; create the shared caches its mounts expect: `mkdir -p <data_dir>/gomod <data_dir>/gocache`.
- **A read-only GitHub token** in `github.token_file`, for the GitHub API's rate limit and for private repos:
  - fine-grained (preferred): repositories `gnolang/gno` and `gnolang/gno-fixes`, permissions *Contents: read-only* and *Pull requests: read-only* (the org may need to approve it);
  - or classic with **no scopes**, if only public repos are tracked: it can read them, and nothing else. (A classic token that can read a private repo needs the `repo` scope, which can also write: don't.)
- **Sign-in with GitHub**, if private repos are tracked (`[github.oauth]`, see the deploy README): a private repo's results are only shown to the users its `viewers_file` lists, signed in; everyone else doesn't see them, in pages, search or `/queue`. Sign-in only identifies users (the OAuth app asks for no scopes). Who may see a repo is not asked of GitHub, as its collaborator check needs push access, which the server's token doesn't have: [`scripts/sync-viewers.sh`](scripts/sync-viewers.sh), run by someone with push access, writes the list from the repo's collaborators, by GitHub user ID (a login can be renamed, then taken). The server rereads it when it changes. Without `[github.oauth]`, private results are not served at all.

### Security

PR code is untrusted.

- **Worker machines** hold nothing but their own job: the coordinator checks out the commit and serves it, with the chain data, on its private address to a token valid for that job only, and takes the report back the same way. They get no GitHub or cloud credentials, and no public IP. They live in a private network of their own, so they can't reach anything but the coordinator's worker endpoint (and each other's SSH, which takes keys only); through it, they reach the internet only for Go and its modules: it tunnels HTTPS (`CONNECT`) to their hosts only. A worker is reinstalled from scratch, its disk wiped, before each job: a job's PR code runs as root, and must not reach the next job, e.g. a `gno-fixes` one's source.
- **Local mode**: builds and replays run in microsandbox VMs that mount only the job's own directory (and the shared Go caches while building), with a minimal environment; the replay VM has no network.

The GitHub token stays on the coordinator: it goes to `git fetch` there through that command's environment only. Keep the token, OAuth secret and viewers files outside `data_dir` (which holds `session.key`, the key signing session cookies, created on first start).

The server never writes to GitHub: its client refuses any request other than `GET`/`HEAD` before it leaves the process (`TestTokenClientReadOnly`), and git only fetches.

## Development

```bash
go test ./...
```

`TestServerEndToEnd` drives the whole pipeline — polling, queue, supersede and cancel, git fetch, build, chain data copy, replay, baseline classification, result pages and reports, private repos behind sign-in — with local git remotes, a fake GitHub and a stand-in `gnoreplay`.

`TestTokenClientLive` reads `gnolang/gno` through the real API when `GNOREPLAY_LIVE_TOKEN` is set.
