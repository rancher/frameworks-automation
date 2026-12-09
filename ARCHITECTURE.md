# Architecture

This is the design reference for the release-automation reconciler. For a
short user-facing intro see [`README.md`](README.md); for the day-zero plan
see the project-mode plan file.

## Goal

When a new tag lands in any managed Rancher repo (rancher, steve, apiserver,
norman, webhook, remotedialer-proxy, wrangler, lasso, dynamiclistener,
remotedialer), open dep-bump PRs in every downstream that ships against
that release line and track each PR end-to-end in a GitHub issue. Humans
review and merge — the bot only opens.

A second mode walks the dependency DAG one layer at a time toward a chosen
leaf-rancher branch, prompting a re-tag at each intermediate layer so every
layer CIs against the new dep set before the next layer ships. This is the
**cascade** path.

No external database. State for each in-flight operation lives inside the
GitHub issue body as a fenced YAML metadata block. Issues + labels are the
state store; issue history is the audit log.

## High-level shape

```mermaid
flowchart LR
    subgraph triggers["Triggers"]
        cron["cron schedule (~15 min)"]
        tag["repository_dispatch<br/>tag-emitted"]
        bumpdep["workflow_dispatch<br/>bump-&lt;dep&gt;"]
        cascadewf["workflow_dispatch<br/>cascade"]
        bumpmerged["repository_dispatch<br/>bump-pr-merged"]
    end

    subgraph repo["automation repo"]
        rec["reconciler<br/>(go run ./cmd/reconciler)"]
        cfg[("dependencies.yaml<br/>VERSION.md per repo")]
        issues[("tracker / cascade<br/>issues + labels")]
    end

    subgraph external["External APIs"]
        gh["GitHub<br/>(issues, PRs, releases)"]
    end

    cron --> rec
    tag --> rec
    bumpdep --> rec
    cascadewf --> rec
    bumpmerged --> rec
    rec <--> cfg
    rec <--> issues
    rec <--> gh
```

The single binary `cmd/reconciler` runs in four modes; the trigger picks
which one. All modes serialize on a workflow-level concurrency lock
(`group: reconciler`) so dispatch and cron runs never race.

## Reconciler modes

| Mode              | Trigger                                       | Purpose                                                                  |
| ----------------- | --------------------------------------------- | ------------------------------------------------------------------------ |
| `cron`            | `schedule` (every ~15 min)                    | Discover new releases we didn't dispatch; poll PRs.                       |
| `dispatch`        | `repository_dispatch` `tag-emitted`           | Fast path for a tag we just emitted (~30s end-to-end).                   |
| `bump-dep`        | `workflow_dispatch` `bump-<dep>.yaml`         | Manual fan-out of one (dep, version) onto a chosen leaf branch.          |
| `cascade`         | `workflow_dispatch` `cascade.yaml`            | Multi-source DAG walk to a leaf branch; prompts re-tag at each layer.    |
| `validate-config` | CI / local                                    | Parse + validate `dependencies.yaml`; no GitHub credentials.             |

CLI flags select the mode and parameters:

```
go run ./cmd/reconciler -mode=cron
go run ./cmd/reconciler -mode=dispatch -repo=tomleb/foo -tag=v0.7.5 -sha=...
go run ./cmd/reconciler -mode=bump-dep -dep=wrangler -version=v0.5.6 -leaf-branch=release/v2.13
go run ./cmd/reconciler -mode=cascade -leaf-branch=main -independents=wrangler=v0.5.6
go run ./cmd/reconciler -mode=validate-config
```

## Package layout

```
cmd/reconciler/        # entrypoint: parses flags, builds Reconciler, dispatches mode
internal/
  config/              # dependencies.yaml + VERSION.md parsing
  github/              # thin GitHub API client (issues, PRs, releases, files)
  pr/                  # bumper: clone, go get, commit, push, open PR
  tracker/             # bump-op tracker issues (one per (dep, version, leaf-branch))
  cascade/             # cascade tracker issues (one per (leaf-repo, leaf-branch))
  reconcile/           # the multi-pass loop tying everything together
.github/workflows/
  reconciler.yaml           # cron entry
  tag-emitted.yaml          # dispatch entry
  bump-wrangler.yaml        # manual per-dep entry (one per independent)
  cascade.yaml              # manual cascade entry
  bump-pr-merged.yaml       # dispatch entry; fired by downstream repos on automation/* PR merge
  notify-bump-merged.yaml   # reusable workflow called by each downstream repo
dependencies.yaml      # the DAG + per-repo policy
```

The two `internal/*` packages worth understanding first are `tracker` and
`cascade` — they are two separate state machines that share the
"issue body as state store" pattern.

## Configuration

### `dependencies.yaml`

Declares the DAG and per-repo policy. Three kinds:

```yaml
repos:
  rancher:
    kind: leaf                                                # final consumer
    module: github.com/rancher/rancher
    deps:
      - {name: steve}
      - {name: webhook, strategy: bump-webhook}
      - {name: wrangler}
      - {name: chart, strategy: order}                        # sequencing-only edge
  chart:
    kind: paired
    module: github.com/rancher/charts
    branch-template: "dev-{rancher-minor}"                    # no VERSION.md
    deps:
      - {name: webhook, strategy: chart-bump}
  steve:
    kind: paired                                              # follows VERSION.md to a rancher minor
    module: github.com/rancher/steve
    deps:
      - {name: wrangler}
  wrangler:
    kind: independent                                         # no rancher pairing
    module: github.com/rancher/wrangler
    deps: []
```

- **leaf** — final consumer (rancher). Receives bump PRs; never bumped into anything else.
- **paired** — auto-PR onto the branch whose VERSION.md row matches the upstream's minor, OR (when `branch-template` is set) onto the template-resolved branch.
- **independent** — auto-PR on `main` only. `release/*` branches require the manual `bump-<dep>` workflow.

Per-dep `strategy:` selects which procedure mutates the working tree. Defaults
to `go-get` if omitted. Strategies in the registry today:

- `go-get` (default) — `go get module@version`.
- `chart-bump` — generic chart-bump playground stand-in. Currently
  unreferenced; retained until the registry is pruned.
- `bump-webhook` — runs the embedded `bump-webhook.sh` against the rancher
  clone (updates `build.yaml`, runs `go generate`).
- `bump-webhook-staging` — runs the embedded `bump-webhook-staging.sh`
  against the rancher clone: same edit as `bump-webhook`, with the chart
  version read from the charts v2 `staging` index for `RANCHER_MINOR`.
  Currently unreferenced (the charts v2 webhook configs use `wait-webhook`
  while rancher-assets owns `build.yaml`); retained until the chart is part of
  rancher/rancher directly.
- `wait-webhook` — runs the embedded `wait-webhook.sh` against the rancher
  clone. It never changes the tree: it checks that `build.yaml`'s
  `webhookVersion` carries the tagged webhook version, and reports "not ready
  yet" until it does.
- `wait-bump-remotedialer-proxy` — runs the embedded
  `wait-bump-remotedialer-proxy.sh` against the rancher clone. It bumps
  remotedialer-proxy in `go.mod` right away (never `build.yaml`), so the PR
  opens without waiting. Once `go.mod` needs no change, it reports "not ready
  yet" until `build.yaml`'s `remoteDialerProxyVersion` carries the tagged
  version.
- `chart-bump-webhook` — runs the embedded `chart-bump-webhook.sh` against
  the chart clone (updates `packages/rancher-webhook/package.yaml`, runs
  `make charts`, prepends `release.yaml`).
- `bump-remotedialer-proxy` — runs the embedded
  `bump-remotedialer-proxy.sh` against the rancher clone (updates
  `build.yaml` and `go.mod`, regenerates via dapper).
- `chart-bump-remotedialer-proxy` — runs the embedded
  `chart-bump-remotedialer-proxy.sh` against the chart clone (updates
  `packages/remotedialer-proxy/package.yaml`, runs `make charts`, prepends
  `release.yaml`).

Script-based strategies don't depend on the downstream having the script
pre-installed: `internal/scripts/` ships the script bodies as `//go:embed`
strings and the bumper materializes each to a temp file at exec time. To
add a new script-based strategy, drop the `.sh` in `internal/scripts/`,
expose it in `scripts.go`, and register a `scriptStrategy` entry in
`internal/pr/strategy.go`.
- `order` — sequencing-only edge: the downstream waits on this dep's bumps to
  merge before its own stage opens, but no in-tree action is taken. Drives
  the cascade DAG; ignored by the bump-op auto-dispatch path.

**Not ready yet.** A strategy may report that its precondition isn't met (a
wait on another automation) instead of succeeding or failing: it returns
`pr.ErrNotReady`, and script strategies exit with status 75 (`EX_TEMPFAIL`).
The bumper then commits and pushes nothing, opens no PR, and returns
`Result.Pending`. The reconciler leaves the bump untouched, logs it, and
retries on its next run, so the run still succeeds. The strategy decides what
is "not ready" and what is an error. Because a bundle is one PR, a not-ready
strategy holds back every dep bundled with it, and the downstream is cloned on
every attempt.

**Waiting after merge.** A strategy that waits on something only after its own
PR has merged (`config.Strategy.Waits()`: the `wait-*` strategies) keeps its
cascade bump open: when the PR merges the bump becomes `waiting` ("merged,
waiting"), not `merged`, so the stage doesn't complete. Each reconcile then
re-runs the strategy against the freshly cloned base branch: not ready keeps it
waiting, and a no-op (the strategy is satisfied and has nothing to change)
marks it `merged`. This only applies to bumps with such a strategy; every other
merged bump is terminal as before. The bump-op (tag-emitted/cron) path doesn't
do this and treats a merged PR as done.

Strategies must be **idempotent** — running one twice on a tree already at the
target version must produce no diff. The bumper relies on `git status` after
all strategies in a bundle have run to detect the no-op case.

`branch-template:` (paired-only) replaces the VERSION.md branch lookup. The
only recognized placeholder is `{rancher-minor}`, filled from the leaf rancher
branch's own VERSION.md row (e.g. `main → v2.16`). Note: the placeholder
expands to the value with the `v` prefix, so `dev-{rancher-minor}` →
`dev-v2.16`, not `dev-v{rancher-minor}`.

**Charts v2 split.** From Rancher 2.16 on, a component's release workflow
stages its chart, rancher/charts indexes it on its `staging` branch, and
there is no `dev-v2.X` branch to bump. The webhook and remotedialer-proxy
cascades therefore each have two configs that split the rancher branches
between them:

```
config                                          rancher branches        DAG
rancher-webhook-legacy(-unrc).yaml              release/v2.15 and older webhook → chart (dev-v2.X) → rancher
rancher-webhook(-unrc).yaml                     main, release/v2.16     webhook → rancher (wait-webhook)
rancher-remotedialer-proxy-legacy(-unrc).yaml   release/v2.15 and older remotedialer-proxy → chart (dev-v2.X) → rancher
rancher-remotedialer-proxy(-unrc).yaml          main, release/v2.16     remotedialer-proxy → rancher (wait-bump-remotedialer-proxy)
```

A webhook or remotedialer-proxy tag lands in whichever config lists the
rancher minor it pairs with (pass 1 skips a config whose leaf table doesn't list it). The cascade
workflows pass both configs as `-config=a,b`, and the reconciler runs the
one whose leaf `version-md` lists `-leaf-branch`. A new rancher minor goes
in the charts v2 config only.

The legacy and charts v2 configs use separate rancher-side strategies, so
the legacy ones can be deleted together with the legacy configs:

- `bump-webhook` (legacy) reads rancher/charts' `index.yaml` on `CHART_REF`,
  the chart repo's `dev-v2.X` branch for the leaf minor.
- The charts v2 configs don't bump `build.yaml`: the rancher-assets
  automation owns the chart versions there until the chart is part of
  rancher/rancher itself. Their rancher stage uses a strategy that waits for
  rancher-assets instead (`wait-webhook`, `wait-bump-remotedialer-proxy`; see
  "Not ready yet" above). `bump-webhook-staging` (reads the `staging` index
  using `RANCHER_MINOR`) is currently unreferenced.

### `VERSION.md` (in each managed repo)

Per-repo source of truth for branch-to-minor mapping. Read at runtime from
the default branch via the GitHub API. The per-repo Release workflow
validates the input version against this same table.

```
| Branch       | Minor | Matching Rancher |
|--------------|-------|------------------|
| main         | v0.8  | v2.16            |
| release/v0.7 | v0.7  | v2.13            |
```

## State storage: tracker issues

Every in-flight op is one GitHub issue. The body has a human-readable
markdown summary on top and a fenced YAML metadata block at the bottom that
the reconciler reads and rewrites each tick:

```markdown
## Targets
- [ ] rancher main          — PR #1234 (open)
- [ ] rancher release/v2.13 — PR #1235 (ci-failing)

<!-- bump-op-state v1
targets:
  - {repo: rancher, branch: main,          pr: 1234, state: open}
  - {repo: rancher, branch: release/v2.13, pr: 1235, state: ci-failing}
superseded_by: null
-->
```

`ExtractState` parses the YAML on read, `EmbedState` rewrites it on save.
The body is regenerated every tick (idempotent given the same state +
timestamp), so cosmetic fixes propagate without waiting for a state
transition.

Two state machines, two issue flavors:

| Flavor        | Identity                  | Labels                                              | Lookup                       |
| ------------- | ------------------------- | --------------------------------------------------- | ---------------------------- |
| **bump-op**   | `(dep, version, leaf-branch)` | `bump-op`, `dep:<name>`, `version:<v>`, `leaf:<repo>:<branch>` | by label set                 |
| **cascade**   | `(leaf-repo, leaf-branch)` | `cascade-op`, `leaf:<repo>:<branch>`                | by leaf label; supersede on explicit-source change |

## Reconciliation passes

The passes that run during a `cron` sweep:

```mermaid
flowchart TB
    p1["pass 1<br/>discover new tags<br/>open bump-op trackers"]
    p2["pass 2<br/>poll open bump-op PRs<br/>update state, close on completion"]
    pC["passCascade<br/>poll cascade PRs<br/>advance stage, open next"]
    p1 --> p2 --> pC
```

`dispatch` and `bump-dep` modes run a single pass-1 iteration scoped to one
(dep, version), then run the remaining passes to keep in-flight ops moving:

```go
case "dispatch":
    r.RunDispatch(ctx, DispatchEvent{Repo, Tag, SHA})  // pass1Dispatch + remaining
case "bump-dep":
    r.RunBumpDep(ctx, dep, version, leafBranch)       // runBump + remaining
case "cascade":
    r.RunCascade(ctx, leafBranch, independents)       // creates/finds cascade issue + remaining
```

### Pass 1 — discover new releases

- **Cron variant** sweeps every upstream's GitHub Releases, synthesizing a
  dispatch for any (dep, version) that doesn't yet have a tracker.
- **Dispatch variant** reacts to one tag-emitted event. Before opening
  trackers it offers the tag to every open cascade via `tryClaimCascadeTag`
  — if a cascade is parked waiting on this dep, the tag fills its
  `TagPrompt` instead of opening a regular bump-op.

Both variants converge on `runBump`, which:

1. Computes targets via `ComputeTargetsForLeafBranch` (which downstreams + branches need this dep version).
2. Finds-or-creates the bump-op tracker; supersedes any older `(dep, prior-version)` tracker on the same leaf-branch.
3. Calls the bumper to open one PR per target.

### Pass 2 — poll PR state

For every open bump-op tracker, fetch each linked PR, derive its state
(`open`, `ci-failing`, `approved`, `merged`, `closed`), compare to the
stored state, rewrite the body. Close the tracker when every target reaches
a terminal state.

### Pass cascade — advance the cascade DAG

Symmetric to pass 2 but for cascade trackers: poll the current stage's
bump PRs, fold tagged versions into later stages' deps, dispatch the next
layer's bumps when a stage clears, close the cascade when the final stage
merges. Detail in [Cascade flow](#cascade-flow) below.

## The Reconciler

`internal/reconcile.Reconciler` ties everything together:

```go
type Settings struct {
    AutomationRepo string  // owner/name of this repo (for tracker issues)
    GitHubToken    string  // App installation token with repo, issues, pull_requests
}

type Reconciler struct {
    cfg      *config.Config
    settings Settings
    gh       *ghclient.Client
    bumper   pr.Bumper
}

func (r *Reconciler) RunCron(ctx) error
func (r *Reconciler) RunDispatch(ctx, DispatchEvent) error
func (r *Reconciler) RunBumpDep(ctx, dep, version, leafBranch string) error
func (r *Reconciler) RunCascade(ctx, leafBranch string, independents map[string]string) error
```

`gh` is the only thing that talks to GitHub; `bumper` is the only thing
that runs `go get` and writes to a downstream. Everything else is logic
over those two.

## Bump flow

The dispatch path on a freshly-emitted tag:

```mermaid
sequenceDiagram
    participant rel as Source Repo (Release workflow)
    participant disp as tag-emitted.yaml
    participant rec as Reconciler (dispatch mode)
    participant gh as GitHub
    participant ds as Downstream repo

    rel->>disp: repository_dispatch tag-emitted {repo, tag, sha}
    disp->>rec: go run -mode=dispatch
    rec->>gh: list open cascades, offer tag
    note right of rec: tryClaimCascadeTag — cascade may absorb the tag
    alt no cascade claimed
        rec->>gh: ComputeTargetsForLeafBranch
        rec->>gh: find-or-create bump-op tracker (dep:X version:Y leaf:Z:B)
        rec->>gh: close prior-version tracker (supersede)
        loop per target
            rec->>ds: clone, go get, commit, push
            rec->>gh: create PR
        end
    end
    rec->>rec: remaining passes
```

A bump-op tracker is **identity by `(dep, version, leaf-branch)`**. When a
new tag arrives for the same dep, an older tracker for that leaf-branch is
closed with a supersede comment and a link to the new tracker; its open PRs
are closed in turn.

## Cascade flow

A cascade is identity-by-`(leaf-repo, leaf-branch)` with an arbitrary set
of source deps. The user supplies independents (e.g. `wrangler=v0.5.6`);
paired components like steve/webhook/norman are auto-resolved at the
leaf-paired branch's latest tag (`paired-latest`) and pinned at creation.

Re-running with the **same explicit source set** merges into the existing
cascade. A different explicit set supersedes — the prior cascade closes,
its open bump PRs are closed too.

### Stage layout

`ComputeStages` walks `forward(independents) ∩ backward(leaf) ∖ independents`
to get the propagation set, adds the leaf, and assigns layers via
iterative relaxation. The walk follows every dep edge regardless of strategy
— `order` edges shape the layering even though they produce no in-tree bump.

Stages are usually `bump → tag`, but a stage can be **bump-only** when
nothing in a later stage needs that repo's tag. Concretely: a tag prompt
exists for repo R at non-final stage N only if some later-stage repo has a
non-`order` edge to R. The chart, for example, is consumed by rancher only
via `order`, so chart's stage opens its bump but never waits on a tag — it
advances as soon as the bump merges.

The final stage is `bump (final)` (no re-tag of the leaf).

Sample DAG: `wrangler → norman → webhook → rancher` and `wrangler → steve → rancher`.
A cascade onto `rancher main` triggered by `wrangler=v0.5.6`:

```mermaid
flowchart TB
    subgraph stage1["Stage 1: bump → tag"]
        b1n["bump norman main<br/>(wrangler@v0.5.6)"]
        b1s["bump steve main<br/>(wrangler@v0.5.6)"]
        t1n["tag norman v0.8.x"]
        t1s["tag steve v0.8.x"]
        b1n --> t1n
        b1s --> t1s
    end
    subgraph stage2["Stage 2: bump → tag"]
        b2["bump webhook main<br/>(norman@v0.8.x)"]
        t2["tag webhook v0.8.x"]
        b2 --> t2
    end
    subgraph stage3["Stage 3: bump (final)"]
        b3["bump rancher main<br/>(steve, webhook, wrangler)"]
    end
    stage1 --> stage2 --> stage3
```

### Stage state machine

```mermaid
stateDiagram-v2
    [*] --> opening: cascade created
    opening --> awaitingBumps: open stage's bump PRs
    awaitingBumps --> awaitingTags: all bumps merged
    awaitingTags --> opening: all tag prompts satisfied<br/>(advance to next stage)
    awaitingBumps --> closed: final stage, all bumps merged
    awaitingTags --> closed: tag-emitted while parked<br/>(claimed by cascade)
    closed --> [*]
```

A tag prompt is satisfied either by an emitted tag (claimed via
`tryClaimCascadeTag` from a `tag-emitted` dispatch) or by `maybeClaimExistingTag`
when the bump turned out to be a no-op and a satisfying tag already
existed on the branch.

### State pinning across re-runs

The cascade's metadata block stores both the explicit and paired-latest
sources. `mergeState` overlays stored Versions onto recomputed Sources, so
once a paired-latest is pinned at creation it doesn't drift even if a
newer tag drops mid-cascade. Same applies to stage bumps' per-Dep
versions.

A subtle correctness point worth noting: when the cascade advances from
stage N to stage N+1, it folds in the recorded tags from **every prior
stage**, not just N. A layer-1 repo (like steve) that gets tagged in stage
1 is still a direct dep of the leaf at stage 3, so the leaf's bump
bundle has to see steve's stage-1 tag.

## Bumper

`internal/pr/bumper.go` is the only place that runs `go get`:

```go
type Request struct {
    Repo       string   // owner/name
    BaseBranch string   // e.g. release/v2.13
    HeadBranch string   // e.g. automation/cascade-42-bump-rancher-main
    Modules    []Module // one or more (path, version) pairs bundled in one PR
    TrackerURL string   // included in the PR body as "Tracker: <url>"
}

type Result struct {
    PR    *PR    // newly opened or reused
    NoOp  bool   // go.mod already at every target version — nothing to commit
    Reuse bool   // a PR already existed on this head branch
    Notes string // human log line
}
```

Flow: shallow clone at `BaseBranch` into a temp dir, `go get` each module,
`go mod tidy`, optional `go mod vendor` if `vendor/` exists, commit, push
the head branch, open the PR via the GitHub client. Bundled modules go
into one PR — cascade stages bundle everything a downstream needs at that
layer so cascade-mid tags CI against the combined post-bump tree.

Branch naming is deterministic so re-runs idempotently dedupe via
`ListOpenPRsByHead`:

- bump-op: `automation/bump-<dep>-<version>-<branch>`
- cascade: `automation/cascade-<issue-number>-bump-<repo>-<branch>`

The cascade name embeds the issue number so a supersede creates fresh
branches that can't collide with the closed PRs of the cascade it replaced.

## GitHub client

`internal/github/client.go` is a thin wrapper over `go-github` exposing
just what the reconciler needs:

```go
FetchFile(ctx, repo, ref, path) (string, error)
GetLatestReleaseTag(ctx, repo) (string, error)
ListReleaseTags(ctx, repo) ([]string, error)
ListOpenIssues(ctx, repo, labels []string) ([]*Issue, error)
ListIssuesAllStates(ctx, repo, labels []string) ([]*Issue, error)
CreateIssue / UpdateIssueBody / CloseIssue
GetPR / ListOpenPRsByHead / CreatePR / ClosePR
```

`ListReleaseTags` queries **published GitHub Releases**, not git tags
(important: a bare `git tag && git push` won't satisfy "is this a release?").

## Concurrency

All four workflow files share `concurrency: { group: reconciler,
cancel-in-progress: false }` so any combination of cron, dispatch, bump-dep,
and cascade runs serializes. No tracker-issue race.

## Extension points

- **New independent**: add a `kind: independent` row to `dependencies.yaml`,
  add a matching `bump-<dep>.yaml` workflow, add a matching input block in
  `cascade.yaml`. The reconciler discovers the rest via VERSION.md.
- **New paired component**: add the row, no workflow plumbing — pass 1
  picks it up on the next cron tick and the cascade picks it up as
  paired-latest.
- **New leaf**: extend `cfg.LeafRepos()`. Pass 1 cron currently assumes a
  single rancher leaf and will need a tweak.
- **New bump strategy**: add a `config.Strategy` constant + register an
  implementation of `pr.Strategy` in `internal/pr/strategy.go`'s
  `strategies` map, then validate it via `config.knownStrategy`. Strategies
  can be `shellStrategy{argv: ...}` for fixed-command bumps or a custom
  type for richer logic — only requirement is idempotence.
- **Sequencing-only edge**: list the upstream in the downstream's `deps:`
  with `strategy: order`. The cascade DAG sees the edge (so layering and
  staging respect it); the bumper and bump-op fan-out skip it.

## Out of scope today

- Re-tagging via the per-repo Release workflow stays manual at every
  cascade-mid layer (devs click `Run workflow` with the next-patch version
  pre-filled by the cascade prompt).
- PR-state polling ceiling is ~15 min on cron for external repos. For
  `automation/*` bump PRs, each downstream repo fires a `bump-pr-merged`
  dispatch on merge, cutting pass-2 latency to ~30s. This uses a workflow-level
  hook in each downstream repo (not a GitHub webhook — no webhook configuration
  required).
- Branch-cut workflow (creating new `release/vX.Y` branches and applying
  tag protection) is deferred.
