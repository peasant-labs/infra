# infra

Shared infrastructure for Peasant Labs: **cloud control plane**, **reusable CI**,
and **container image maintenance**.

Anything another `peasant-labs` repository calls as a workflow, trusts as a build
input, or deploys through lives here.

## Areas

| Area | Path | What it is |
|---|---|---|
| Cloud control plane | `stacks/`, `modules/terraform/` | Terraform roots for `village-production` and `pkgs-production` |
| Reusable CI | `.github/workflows/runner-router.yml` | the single source of truth for routing jobs to the self-hosted runner pool |
| Container images | `runner-image/`, `.github/workflows/runner-image.yml` | the `quay.io/peasant-labs/github-runner` recipe, its publishing, and its keyless signing |
| Runner pool module | `modules/nixos/`, `flake.nix` | run your own pool by importing `nixosModules.default` |
| Release tool | `tools/release/` | the `release-intent` CLI that plans and checks merge-queue releases in every repository |

## Cloud control plane

The Terraform roots under `stacks/` manage the production Cloudflare R2 buckets
and the `pkgs.peasantlabs.org` package custom domain. State is stored in the
dedicated Railway PostgreSQL service `terraform-state` with the `pg` backend;
each root has its own database and login role, supplied by the
`TF_STATE_DATABASE_URL` secret on its GitHub environment. The manual
`.github/workflows/terraform-deploy.yml` workflow plans and applies each stack
after its environment gate; it needs `CLOUDFLARE_API_TOKEN` as a secret and
`CLOUDFLARE_ACCOUNT_ID` and `CLOUDFLARE_ZONE_ID` as variables.

## Running your own pool

Add `infra` as a flake input and import the module. It configures the podman
options it needs, pulls and verifies the signed image, and runs the containers.
The defaults point at the `peasant-labs` image, so a minimal host needs only a
registration token:

```nix
{
  inputs.infra.url = "github:peasant-labs/infra";

  outputs = { nixpkgs, infra, ... }: {
    nixosConfigurations.desktop = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        infra.nixosModules.default
        ({ config, ... }: {
          CUSTOM.services.github-runner = {
            enable = true;
            tokenFile = config.sops.secrets.runner-token.path;
            count = 4;
          };
        })
      ];
    };
  };
}
```

Publishing your own image means overriding `imageRef` **and** `imageSigner`
together; the signer must be the workflow that signed the digest. See `AGENTS.md`.

## The runner pool

The shared router targets the desktop's per-job MicroVM scale set by default.
It reads the dispatcher's health and capacity heartbeat and chooses the caller's
fallback when the pool is unavailable or full. Deployment and caller cutover
must be verified separately; the generic persistent-container module remains
available for other hosts, and a host that retires it keeps the module importable
for rollback (see `docs/runner-pool.md`).

```yaml
jobs:
  determine-runner:
    uses: peasant-labs/infra/.github/workflows/runner-router.yml@<reviewed-40-character-commit-sha>
    with:
      fallback: '["ubuntu-24.04"]'
    secrets:
      RUNNER_STATUS_TOKEN: ${{ secrets.RUNNER_STATUS_TOKEN }}

  my-job:
    needs: determine-runner
    runs-on: ${{ fromJson(needs.determine-runner.outputs.runner) }}
```

Never inline a runner-availability probe. See `AGENTS.md` for the full
invariants and the image trust model.

## The release tool

`tools/release` is its own Go module
(`github.com/peasant-labs/infra/tools/release`). It builds `release-intent`,
the CLI each repository's workflows run to check PR titles, plan the next
version, write release content, and check the repository's workflows against
its merge-queue policy (`.github/release-queue.policy.yml`).

A repository does not import the module. Its workflows check out this
repository at a full commit SHA and build the command from that checkout:

```yaml
- uses: actions/checkout@<sha>
  with:
    repository: peasant-labs/infra
    ref: <40-hex infra commit>
    path: infra-tool
- run: go build -o "$RUNNER_TEMP/release-intent" ./tools/release/cmd/release-intent
  working-directory: infra-tool
```

The [contract and freeze handoff reference](tools/release/README.md) describes
the report, state and plan files and the new commands.

Run its checks with `make release-tool-check` (gofmt, build, vet, test). The
`Release tool` workflow runs the same steps on every pull request.

### Changelog corrections

A normal reviewed PR may correct changelog prose, including earlier sections,
reference-link definitions, and the `[Unreleased]` block. It may not add,
remove, reorder, rename, or re-date a real release heading, or change a
protected version field: those remain bot-only, including prior release dates.
A normal PR may not add a second `[Unreleased]` block. `[Unreleased]` is the
human channel; the generator carries its entries into the next section when they
are present in its base input.

For example, Peasant's [0.18.0](https://github.com/peasant-labs/peasant/tree/v0.18.0)
and [0.18.1](https://github.com/peasant-labs/peasant/tree/v0.18.1) were tagged
but never published; 0.18.2 followed. Their prose and reference links are
corrections for a reviewed PR, not new release headings.

The release PR is generated from the source tip's changelog: it preserves
reviewed corrections and adds the new section. Candidate freshness regenerates
from that candidate's first parent. An ordinary correction is not a release
candidate, and changelog-changing subjects are excluded from the pending set;
keep a releasing code change in a separate PR so its release intent is counted.
Only a fresh release candidate is eligible for tagging. The planner recognizes
that candidate by a release title and a changelog change; those facts do not by
themselves authenticate who opened the PR. Before re-pinning, consumers must
add the [plan-job provenance check](tools/release/README.md#before-re-pinning).
The title guard requires a PR other than the bot's release PR that touches the
changelog to have no level and not use the `release` type, for example
`docs(changelog): ...`.
This applies to an adoption PR that adds the changelog too.
Rebuilds match generated lines exactly: rewording one in an untagged section
can cause the original line to reappear.

### Prepare a release branch locally

In a job with **no App credential**, check out the configured release bot
branch at the source branch's tip and run from the repository root:

```sh
release-intent release-pr --branch <source-ref> --commit [--freeze-plan <file>] [--current <existing-release-ref>] [--floor <sha>]
```

`--commit` is an alternative to `--write` and `--check`, not an additional
switch. It requires a clean index and permits unstaged regular files
covered by the source config's `protected_paths`, plus `freeze_outputs` only
when a validated `--freeze-plan` is supplied. Each frozen surface must have a
dirty numbered primary document, as described in the
[freeze handoff reference](tools/release/README.md). It
uses the source commit's config and refuses unsafe or duplicate output paths,
symlinks, multiply linked files, non-regular or missing source files, and an
active Git reference hook.
It stages only the generated changelog, named JSON version-field changes, and
permitted protected and plan-authorized freeze paths,
verifies the staged paths and bytes, then creates one local commit with the fixed
releaser-bot author and committer and the source commit's timestamp. The JSON
bytes outside the named field stay unchanged. The config refuses protected-path
patterns that match the changelog or a version file. The validated source and
exact commit title are printed as
`source=` and `title=`. `push=true` means the checked-out
bot branch now points to that commit; its HEAD can be bundled against the source
commit. `push=false` means the existing `--current` branch already has the
same validated title and fresh, in-scope content and merges
cleanly; no commit is made. Omit `--current` when there is no existing branch.
An unreadable current ref, a required push with no generated changes, or a
version-only result with no changelog change is an error, not a no-op. The
planner identifies release candidates by their release title and changelog
change. After an
interrupted or failed staging operation, discard
the incomplete checkout and retry from a clean one. The new mode requires a
Unix runner; existing `--write` remains a working-tree-only operation.

This command does not push, tag, create a PR, or verify permission to publish.
The separately required independent pre-push verifier and its workflow safety
gates must still be implemented and reviewed before enabling the release pilot.
The workflow policy recognizes both `--write` and `--commit` as the mode that
prints the push decision. A consuming workflow still needs its own reviewed
policy and workflow integration before it can use the commit mode.

### What a consumer workflow may do with a credential

`release-intent check-workflows` does not try to read every way a shell can
write a ref. It confines the credentials instead, and rejects anything it does
not list. `--print-required` prints the sorted context names even on a rejected
tree, but still exits with the policy verdict.

**Release, bot and publish work is split between jobs.** A job without a
credential does the work. A job with the credential moves prepared bytes or
calls `gh`, and takes everything it pushes from the first job. A listed comment
job has the explicit reviewed-script exception described below.

The following diagram illustrates credential confinement, not a complete
safe tag-push job graph: the independent pre-push verifier is still required.

```
plan (no credential)                    release (credential), needs: [plan]
  build release-intent, plan, verify      checkout          persist-credentials: false
  release-pr --commit                     download-artifact name: release-bundles, path: bundles
  git tag -a <tag>                        create-github-app-token
  git bundle create bundles/*.bundle      git fetch bundles/tag.bundle "refs/tags/${TAG}:refs/tags/${TAG}"
  read the merge queue, queue-gate        git -c <fixed credential helper> push origin "refs/tags/${TAG}:refs/tags/${TAG}"
  upload-artifact release-bundles         git fetch bundles/release.bundle automation/release:automation/release
  outputs: tag, action, push, gate, ...   git -c <fixed credential helper> push --force origin automation/release
                                          gh pr create | edit | merge | close  -- automation/release
```

The two jobs run on separate runners, so nothing the first job does (a
`$GITHUB_ENV` or `$GITHUB_PATH` entry, a git config or hook, a rewritten
action) can reach the job that holds the credential. The handoff is job
outputs, read into the step env (`TAG: ${{ needs.plan.outputs.tag }}`), and
one artifact holding git bundles.

**The rules:**

- **`default-token-read-only`.** Every workflow and every job declares
  `permissions:`. Every scope is `read` or `none`, except `id-token: write`
  (OIDC publishing) anywhere, and `contents: write` only in the workflow that
  runs on nothing but a pushed release tag. Every `actions/checkout` sets
  `persist-credentials: false`.
- **`credentials-stay-in-listed-jobs`.** A credential is the App token that
  `actions/create-github-app-token` mints (and every output of that step), the
  secrets a mint step reads, the policy-named comment PAT, and the default token
  where it may write. Only the policy's release job, its bot and comment jobs,
  and the tag-triggered publish jobs may
  mint or read one, and there only in the mint step's inputs and in the
  step-level `env:` of a run step, under `GH_TOKEN`, `GITHUB_TOKEN` or
  `APP_TOKEN` or `JOURNEY_APP_TOKEN`. A policy-named PAT is accepted only in
  the listed comment step's own env, not in a mint input. When a PAT is
  listed, workflow YAML must use unique mapping keys and no aliases: those
  forms could otherwise hide a secret from the reader.
- **`credential-jobs-use-pinned-actions`.** A job that may hold a credential
  uses only `actions/checkout` (`persist-credentials`, `fetch-depth`,
  `fetch-tags`), `actions/download-artifact` (`name`, and `path` set to a
  literal subdirectory) and `actions/create-github-app-token` (`app-id`,
  `client-id`, `private-key`, `owner`, `repositories`, `permission-contents`,
  `permission-issues`, `permission-pull-requests`), each pinned to a 40-hex
  commit. A comment checkout may also set `ref` to the default-branch
  expression and `path: reviewed`, and a `workflow_run` comment job's download
  must also set `run-id` to `${{ github.event.workflow_run.id }}` and
  `github-token` to `${{ github.token }}` (see below); no other download takes
  either input. A tag-triggered publish job may also use `actions/setup-go`
  (`go-version-file`, `cache`), and its `actions/checkout` may take
  `repository: peasant-labs/infra` with `ref`, `path` and `sparse-checkout`:
  that is how the job builds the release tool (see **Prepared Release
  assets**). No other setup action, no upload, no reusable workflow, no
  container. A release-upload action such as `softprops/action-gh-release` is
  refused with a message naming the `release-publish` template.
- **`credential-jobs-run-no-general-steps`.** Every run step of that job is one
  plumbing template or one credential template. The job runs on one literal
  GitHub-hosted label (`ubuntu-latest`, `ubuntu-24.04`, `ubuntu-22.04`), never
  an expression (a runner-router output included), `self-hosted`, a label list
  or a group: a hosted runner is a fresh machine per job. No service container,
  no `working-directory`, and every step's env (workflow, job and step) holds
  only `GH_TOKEN`, `GITHUB_TOKEN`, `APP_TOKEN`, `JOURNEY_APP_TOKEN`, `TAG`,
  `TITLE`, `BODY`, `PRERELEASE`, `LATEST`, `PR_NUMBER`, `EVIDENCE_DIR`,
  `GOWORK` and `EXPECTED_HEAD`. `PR_NUMBER`, `EVIDENCE_DIR` and `JOURNEY_APP_TOKEN` are
  comment-job-only; `GOWORK` is publish-job-only, and only the tool build's own
  step env may set it; `EXPECTED_HEAD` is bot-job-only.
  Every `needs.<job>` it reads is in its `needs:`,
  and every artifact it downloads is uploaded by a job in its `needs:`.
- **`credential-steps-run-one-template`.** A step that receives a credential
  runs exactly one credential template, on the job's own bot branch from the
  release config, the triggering tag, or the triggering PR as appropriate.
  A comment job and its comment steps must not set `continue-on-error`.
- **`release-assets-one-atomic-create`.** A publish job that publishes
  release assets is exactly the five-step publisher under **Prepared Release
  assets** below: tool checkout, setup-go, build, `release-dist` download, one
  `release-intent publish-release`, in that order, with no `if` and no
  `continue-on-error` on any of them, under a `concurrency` group keyed on the
  tag with `cancel-in-progress: false`. A `gh release create` that names assets
  is the retired form and is refused. (The rule id is kept from that form.)
- **`tag-publish-verifies-the-tag`.** In every workflow that runs on pushed
  tags, every job that can publish (`contents: write` or `id-token: write`)
  needs a **tag-verify job**, and its `if` calls no status function
  (`success()`, `failure()`, `always()` or `cancelled()`, in any case and with
  any spacing before the `(`) and reads no `needs.<job>.result`. GitHub adds
  its implicit `success()` check only when the expression calls no status
  function, so those are the spellings that would run the publish job after a
  failed or skipped verify job. `verify-tag` exits 0 only when the tag is the
  release prefix plus an X.Y.Z version and the default branch reaches its
  commit, reading the release config from that branch. A tag push needs only a
  write to `refs/tags/`, so nothing publishes a tag the tool has not checked.

  An unfiltered `push` includes tag pushes, whether written as a scalar, in an
  event list, with a null or empty mapping, or with only path filters (GitHub
  does not apply path filters to tag pushes). Explicit `tags` or `tags-ignore`
  filters, including alongside branch filters, are tag-capable. A push with
  only branch filters is not. The checker refuses malformed or ambiguous
  publisher triggers rather than assuming they exclude tags. This does not
  broaden the separate `contents: write` exception: that still requires the
  single, explicit release-tag-only trigger.

  The tag-verify job's success is the verdict on the tag, so it is confined
  the way a credential job is. It holds no credential and no write, runs on
  one literal GitHub-hosted label, carries no job-level `if` (a skipped verify
  job must skip every job that needs it), and runs only these steps:

  | step | shape |
  |---|---|
  | `repo-checkout` | `actions/checkout@<40-hex>` with `persist-credentials: false` and optionally `fetch-depth`, `fetch-tags` |
  | `tool-checkout` | `actions/checkout@<40-hex>` with `repository: peasant-labs/infra`, `ref: <40-hex>`, `path: <dir>`, `persist-credentials: false`, and optionally `sparse-checkout` |
  | `setup-go` | `actions/setup-go@<40-hex>` with `go-version-file: <dir>/tools/release/go.mod` and `cache: false` |
  | `build` | `go build -C <dir>/tools/release -o "${RUNNER_TEMP}/release-intent" ./cmd/release-intent`, with `GOWORK: "off"` |
  | `verify` | `"${RUNNER_TEMP}/release-intent" verify-tag --tag "${GITHUB_REF_NAME}" --branch "origin/${DEFAULT_BRANCH}"` (`--branch` may also be `"${DEFAULT_BRANCH}"` or `"refs/remotes/origin/${DEFAULT_BRANCH}"`) |

  Every input is a literal. The env (workflow, job and step) holds only
  `DEFAULT_BRANCH: ${{ github.event.repository.default_branch }}` and
  `GOWORK: "off"`. No step sets `shell`, `working-directory`, `if` or the
  `continue-on-error` key, and the job sets no `defaults`, `container`,
  `services`, `strategy` or the `continue-on-error` key. The workflow sets no
  `defaults` either. Each run step is exactly one command, read by the same
  reader as a credential step, so the step exits with the command's status.

  The policy refuses the `continue-on-error` **key**, not a spelling of its
  value: GitHub evaluates the key as a value, and the documented
  `continue-on-error: ${{ fromJSON('true') }}` form makes it true at run time.
  A literal-only comparison would be a bypass, so an absent key is the only
  shape the checker accepts wherever this or another rule says
  "no `continue-on-error`".

  Each limit closes one way the job could succeed without the tool's yes:
  - The single-command reading refuses `|| true`, `; exit 0`, `| cat`, a
    second line, `set +e`, `& wait` and a custom shell such as `bash {0}`.
  - The tool runs by its absolute path, and the env refuses `PATH`, so neither
    a `PATH` entry nor a stub on `PATH` can answer in its place.
  - `GOWORK=off` stops a `go.work` file in the tag's checkout, which sits in a
    parent directory of the tool, from replacing the tool's modules.
  - `cache: false` keeps setup-go from restoring a build cache written by
    another run.
  - The env refuses `BASH_ENV`, `GOFLAGS`, `GOTOOLCHAIN` and `GOPROXY`, each
    of which can change what runs or what the build compiles.

  The pre-tag checks of `release-actions-gated` are read through the same
  single-command reader.

- **`release-tag-checked-before-push`.** The release job is the only job that
  can write a tag, and a tag-triggered workflow runs the workflow files of the
  tagged commit, so the tag has to be checked before it leaves that job.
  - The release workflow triggers only on `push`, `schedule` and
    `workflow_dispatch`: never on a pushed tag, a `workflow_run`, or another
    event without its own proof for a release job. Its `push` must therefore
    have branch filters and no tag filters; an unfiltered `push` includes tags.
  - The release job's `if` proves the run is on the default branch: the
    comparison `github.ref == format('refs/heads/{0}', github.event.repository.default_branch)`
    is one conjunct of a conjunction. A disjunction, a negation, a second
    comparison, or a literal branch name is refused: the checker cannot prove
    a literal names the default branch, and a run on another branch executes
    that branch's copy of the workflow.
  - After fetching the tag from its bundle and before pushing it, a
    `check-tag-ancestor` step runs `git merge-base --is-ancestor
    "refs/tags/${TAG}" "${GITHUB_SHA}"` under the tag push's own `if`. The
    check and the push use the same `if`, and that condition may compare only
    a completed planning job's outputs (for example
    `needs.plan.outputs.tag-action == 'tag'`). It may not read `steps`, `env`,
    `job` or a function: GitHub evaluates each step's `if` at that step's own
    time, so `steps.check-tag.outcome` is absent while the check is evaluated
    and `skipped` while the push is evaluated. That is how the same text can
    skip the check and then run the push; the condition is therefore
    time-invariant, and the push's implicit `success()` check is what makes
    it run only after the check succeeded. Neither the check step, the tag
    push, nor the release job may set the `continue-on-error` key at any
    value: GitHub evaluates the key as a value, so an expression such as
    `${{ fromJSON('true') }}` would make a failed check report success. The
    tag push's `if` calls no status function either, so a failed check skips
    the push through GitHub's implicit `success()` check instead of being
    overridden by `always()`, `failure()`, `cancelled()` or `success()`.

  For a `push`, `github.sha` is the pushed branch's tip; for a `schedule`, the
  latest commit on the default branch; for a `workflow_dispatch`, the commit
  of the selected ref. With the job `if` above, each is a default-branch
  commit, so the check means the tag names a commit that is already on the
  default branch, or is that commit. A run that executes another branch's copy
  of the workflow is outside this checked tree: the copy is unreviewed, and no
  check of the default branch can see it. The release job's repository
  checkout must keep full history (`fetch-depth: 0`): the check reads the
  tag's local ancestry, and a shallow checkout fails closed instead of proving
  anything.

- **Every no-`continue-on-error` clause refuses the key, not a value.** The
  title-guard job and every step of it, every step `release-actions-gated`
  gates, the tag-verify job, the tag ancestry check, the tag push and the
  release job all refuse the `continue-on-error` key whatever its value:
  GitHub evaluates the key as a value, and the documented
  `${{ fromJSON('true') }}` form makes a failed check or job report success.
  Drop the key; a literal `false` is refused too, because the checker cannot
  tell a literal from an expression it cannot evaluate.

**Release-tag ruleset (maintainer step).** A repository that turns tag mode on
must restrict release-tag creation to the releaser App with a repository
ruleset targeting the release tag prefix, whose only bypass actor is that App.
That includes fairtrade, whose `npm-publish.yml` trusts every tag under its
prefix. The checker cannot read repository settings, so this is a recorded
operator step per repository; it does not replace any check above.

| plumbing template (no credential) | command |
|---|---|
| `fetch-bundle-branch` | `git fetch [--no-tags] <file>.bundle <own bot branch>:<own bot branch>` |
| `fetch-bundle-tag` (release job) | `git fetch [--no-tags] <file>.bundle "refs/tags/${TAG}:refs/tags/${TAG}"` |
| `check-tag-ancestor` (release job) | `git merge-base --is-ancestor "refs/tags/${TAG}" "${GITHUB_SHA}"` |
| `build-release-tool` (publish job) | `go build -C <tool checkout>/tools/release -o "${RUNNER_TEMP}/release-intent" ./cmd/release-intent`, with `GOWORK: "off"` in that step's env |

| credential template | command |
|---|---|
| `push-own-branch` | `git [-c <fixed credential helper>] push [--force-with-lease\|--force] [--no-verify] origin <own bot branch \| HEAD:<own bot branch>>` |
| `push-own-branch-lease` (bot job) | `git [-c <fixed credential helper>] push --force-with-lease="refs/heads/<own bot branch>:${EXPECTED_HEAD}" origin refs/heads/<own bot branch>:refs/heads/<own bot branch>` |
| `push-own-branch-create` (bot job) | `git [-c <fixed credential helper>] push --force-with-lease="refs/heads/<own bot branch>:" origin refs/heads/<own bot branch>:refs/heads/<own bot branch>` |
| `push-release-tag` (release job) | `git [-c <fixed credential helper>] push origin "refs/tags/${TAG}:refs/tags/${TAG}"` |
| `pr-create` | `gh pr create --head <own bot branch> [--base <branch>] [--title <text>] [--body <text>]` |
| `pr-edit`, `pr-close` | `gh pr edit\|close [--title\|--body\|--comment <text>] [--] <own bot branch>` |
| `pr-merge` | `gh pr merge (--auto [--squash\|--merge\|--rebase] \| --disable-auto) [--] <own bot branch>`; in the release job only in the arm and hold steps |
| `merge-queue-read` | `gh api graphql [-F name=literal]... -f query='<a mergeQueue query>' [> file]` |
| `release-view`, `release-edit`, `release-create` (publish jobs) | `gh release view\|edit\|create <triggering tag> [...]`; `create` passes `--verify-tag`, and `create`/`edit` may pass `--draft[=<true\|false>]`; none names assets, and `view` takes no `--json`/`--jq` |
| `release-publish` (publish jobs) | `"${RUNNER_TEMP}/release-intent" publish-release --tag "$TAG" --repo "$GITHUB_REPOSITORY" --assets dist/<dir> --notes dist/<file> --prerelease "$PRERELEASE" --latest "$LATEST" [--require-immutable]` (see **Prepared Release assets**) |
| `pr-comment` (`pull_request` comment job only) | `gh pr comment "$PR_NUMBER" [--repo "$GITHUB_REPOSITORY"] [--edit-last] [--create-if-none] (--body-file\|-F) <file>` |
| `run-reviewed-script` (comment job, both modes) | `node reviewed/<policy reviewed_script>` |

The `gh release list` template and the `--json`/`--jq` form of `release-view`
are retired: `release-publish` reads and verifies the release itself. The
plain view remains an existence check for notes-only flows.

The variable parts are typed:

- For GitHub App installation tokens, `<fixed credential helper>` is exactly
  `credential.helper='!f() { echo "username=x-access-token"; echo "password=${APP_TOKEN}"; }; f'`,
  with `APP_TOKEN` mapped to the minted token in the step env. The single
  quotes keep the token out of Git's argument vector and persistent config;
  Git invokes the helper for its HTTP Basic credentials. The `-c` option is
  optional, but when present only this helper is accepted: a bearer
  `http.extraheader` is not a Git push template.
- `TAG` is mapped from the planner's `tag` output: `steps.<plan>.outputs.tag`,
  or a `needs.<job>.outputs.<name>` that job maps from it. In the publish
  workflow it is mapped from `${{ github.ref_name }}`, or the command reads
  `"$GITHUB_REF_NAME"`. The tag refspec is written on both sides: git splits a
  refspec at its last `:`, so a `:` in `TAG` leaves a source that names no ref
  and the push fails, instead of retargeting it.
- A bot PR is named by the job's own bot branch, never by a number: a number from
  the planning job's outputs could name any PR, and the App token would then
  retitle, arm, disarm or close it. A comment job instead maps `PR_NUMBER`
  exactly from `${{ github.event.pull_request.number }}`.
- `EXPECTED_HEAD` (for `push-own-branch-lease`, bot job only) is mapped from
  `${{ needs.<prepare>.outputs.expected_head }}`, where `<prepare>` is one
  direct needed credential-free preparation job that declares `expected_head`
  from one of its own step outputs. This template is scoped to updates with a
  non-empty expectation: `<prepare>` emits its exact 40-hex OID, and the push
  step's own `if:` must carry `needs.<prepare>.outputs.expected_head != ''` as a
  top-level conjunct with no disjunction (`||`). Declaring an output does not
  prove a successful producer actually emitted a non-empty value, and GitHub
  evaluates a missing or skipped job output to `""`, which would turn the lease
  into an empty-expectation absence assertion; separate branch-creation support
  needs its own explicit absence proof and empty lease. The policy therefore
  fails closed on an undeclared, non-direct, or unguarded output, requires the
  explicit `refs/heads/<own bot branch>:refs/heads/<own bot branch>` refspec
  (populated locally by bundle fetch, with no `HEAD` source), forbids
  `--force`, `--no-verify`, bare `--force-with-lease`, and extra push targets,
  forbids `continue-on-error` on the push job, push step, and preparation
  job/step, and forbids status functions (`always()`, `failure()`,
  `cancelled()`, `success()`) or `needs.<job>.result` in the push job's or push
  step's `if:` so a skipped `<prepare>` job never runs the push.
- `push-own-branch-create` (bot job only) creates a missing bot branch using
  Git's empty-expectation lease (`--force-with-lease="refs/heads/<own bot branch>:"`,
  meaning the remote ref must not exist) and the explicit
  `refs/heads/<own bot branch>:refs/heads/<own bot branch>` refspec. It refuses
  `EXPECTED_HEAD` in the step env, `--force`, `-f`, `--no-verify`, a bare or
  non-empty lease, extra options or operands, and unqualified or `HEAD`
  sources. The push step's own `if:` must carry
  `needs.<prepare>.outputs.bootstrap == 'true'` as a top-level conjunct with no
  disjunction (`||`), where `<prepare>` is one direct needed credential-free
  preparation job that declares `bootstrap` from one of its own step outputs,
  with the same `continue-on-error`, status-function, and `needs.<job>.result`
  refusals so a skipped or failed preparation job can never trigger branch
  creation.
- `<text>` is literal, or double-quoted env names that carry no credential,
  such as `"${TITLE}"`.

No run text in such a job holds a `${{ }}` expression: an expression is
pasted into the script before the shell runs, so a value from the planning job
could end a quote and add a command. A second line, a separator, a pipe, a
substitution or a here-document is refused. An interpreter or a repository
script is refused except for the reviewed-script template below. The helper's
fixed single-quoted literal is the sole permitted shell-valued Git config, not
permission to run general shell code.

**Comment jobs and inline evidence.** A policy can list a comment job without
a bot branch:

```yaml
comment_jobs:
  - workflow: journey.yml
    job: evidence
    reviewed_script: frontend/scripts/journey/ci-post-evidence.mjs
    pat_secret: JOURNEY_GITHUB_USER_PAT
```

`reviewed_script` and `pat_secret` are required for `run-reviewed-script`;
omit them for a job using only `pr-comment`. The mint is gated on the
`pull_request` event, as is the comment step, and explicitly passes one literal repository,
`permission-contents: read`, `permission-issues: write` and
`permission-pull-requests: write`. The default token remains read-only. The
script job checks out the current repository with `ref: ${{
github.event.repository.default_branch }}`, `path: reviewed` and
`persist-credentials: false`. It downloads an artifact from a needed job into
a literal directory disjoint from the entire checkout, passes that directory
as `EVIDENCE_DIR`, and runs exactly the listed script with the PAT and App token
only in its step env. Checkout and the matching download are unconditional,
precede the script and cannot mask errors. No general step is allowed.

This exception accepts a **personal user PAT** to preserve inline media. The
checker cannot bound the PAT's grants or inspect what the reviewed script
does. A same-repository PR can change its own workflow, and the script reads
PR-controlled evidence and paths. The default-branch checkout and separate
artifact directory protect the script and its imports from artifact overwrite;
they do not make hostile evidence safe. Protect the default branch, review
the script and its dependencies and constrain file paths in the script. Fork
PRs normally receive no secrets. Operators accept this residual trust; it is
not equivalent to a single `gh` command.

**`pull_request_target` is refused in every comment job's workflow**, in both
modes below. It runs with secrets in the base repository on a pull request's
behalf, which is what the comment class exists to avoid. It is not a member of
the checker's event set, so no rule can be satisfied by it, and a workflow
that lists a comment job and names it fails `credential-steps-run-one-template`.

**Comment jobs for fork and Dependabot PRs: the `workflow_run` mode.** A
`pull_request` run from a fork or from Dependabot gets no secrets, so the
modes above cannot comment there. A comment job whose workflow triggers on
`workflow_run` runs in the base repository with secrets, downloads the
producing run's artifact, and comments. The checker reads the mode from the
workflow's trigger, so a `pull_request` comment job keeps every rule above
unchanged. A `workflow_run` comment job is listed in the policy with both
`reviewed_script` and `pat_secret`:

```yaml
# .github/workflows/apidiff-comment.yml
on:
  workflow_run:
    workflows: [Tests]
    types: [completed]
permissions:
  contents: read
jobs:
  comment:
    if: >-
      github.event.workflow_run.event == 'pull_request'
      && github.event.workflow_run.conclusion == 'success'
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      actions: read
    steps:
      - uses: actions/checkout@<40-hex>
        with:
          ref: ${{ github.event.repository.default_branch }}
          path: reviewed
          persist-credentials: false
      - uses: actions/download-artifact@<40-hex>
        with:
          name: go-apidiff-comment
          run-id: ${{ github.event.workflow_run.id }}
          github-token: ${{ github.token }}
          path: evidence
      - env:
          GH_TOKEN: ${{ secrets.APIDIFF_COMMENT_PAT }}
          EVIDENCE_DIR: evidence
        run: node reviewed/scripts/ci-post-apidiff-comment.mjs
```

The checker accepts the mode only when all of these hold, each under
`credential-steps-run-one-template` unless noted:

- **Trigger.** `on:` is `workflow_run` alone, with exactly one literal producing
  workflow in `workflows:`, `types: [completed]`, and no other key. A second
  trigger of any kind is refused. `pull_request_target` is refused here as in
  every comment workflow (above), and is reported once.
- **Gate.** The job's own `if` carries `github.event.workflow_run.event ==
  'pull_request'` as one conjunct, with no disjunction. A gate on a step does
  not count: the checkout and download would still run. The `pull_request`
  comparison is not a gate here: `github.event_name` is `workflow_run`.
  Further conjuncts are accepted and optional; the example adds
  `github.event.workflow_run.conclusion == 'success'`, which skips runs of a
  producer that failed or was cancelled before it uploaded evidence.
- **No PR code.** The job's only checkout is the default branch (`ref: ${{
  github.event.repository.default_branch }}`, `path: reviewed`,
  `persist-credentials: false`), unconditional and before the script. There is
  no other checkout, no `repository:` input and no setup action. The checker
  never reads the PR head, so the script runs reviewed code only.
- **Evidence.** One unconditional download before the script, from the run
  that triggered this one, into a literal directory that is `EVIDENCE_DIR` and
  does not overlap `reviewed`. The download passes exactly `run-id: ${{
  github.event.workflow_run.id }}` and `github-token: ${{ github.token }}`, and
  no `repository` input. The token is required because
  `actions/download-artifact` honors `run-id` only when it is given a token;
  without one it searches the comment workflow's own run, not the producing
  run, and finds nothing. It is the read-only default token, not a write
  credential. Any other value is refused: a missing token, a secret or the
  policy PAT, another expression (including `secrets.GITHUB_TOKEN`), a
  literal, and `github-token` in a `pull_request` comment job. The PAT stays
  script-only. The job grants `contents: read` and `actions: read` (the two
  explicit reads in the example, or `permissions: read-all`; both are
  accepted). The no-write guarantee is `default-token-read-only`, which
  refuses every write scope on the default token in every workflow, so this
  mode adds no write of its own. If a job did let the token write,
  `credentials-stay-in-listed-jobs` would also flag `github.token` in the
  download's inputs, because a writable default token is a credential.
- **Credential.** The policy PAT is the only credential: in the env of the one
  reviewed-script step, never in a general step, workflow or job env, an
  output, an action input (the download's `github-token` included) or run text
  (`credentials-stay-in-listed-jobs`). The job mints no App token
  (`credentials-stay-in-listed-jobs`), and
  `JOURNEY_APP_TOKEN` and `PR_NUMBER` are refused, because the event carries
  no pull request and the number comes from the artifact.
- **Template.** The only credential step is `run-reviewed-script`, exactly
  once. `gh pr comment` is not available: its target would be a number read
  from PR-controlled evidence, and only the reviewed script can validate it.
  Any other step is a general step (`credential-jobs-run-no-general-steps`).
- **Failure.** No `continue-on-error` on the job or any comment step, and the
  script step's `if` calls no status function.
- **Workflow.** Every job of a workflow that names `workflow_run` must be a
  listed comment job. This is a deliberate scope limit, not a one-job rule: a
  workflow may list several comment jobs, and it applies to a `workflow_run`
  workflow even when it lists none, so such a workflow with any job is refused.
  An unreviewed job there would run in the base repository with secrets and
  the PR author's artifacts in reach. The one exception is the release job's
  workflow, which its own trigger rule (`release-tag-checked-before-push`)
  already refuses, so it is not reported twice. A credential-free probe job
  (for example one that checks that the artifact exists before the comment job
  runs) would need its own typed job class; none exists, so no workflow_run
  workflow may hold one. That class is a recorded follow-up.

**Missing artifact versus a stale run.** These are different outcomes.

- A **missing artifact fails closed**: the download fails and the job is red.
  A clean no-op would need `continue-on-error` on the download (refused,
  because it also hides a failed download that should be an error) or a
  conditional download, and the checker accepts neither. A producer that wants
  quiet runs should upload the artifact on every `pull_request` run (an empty
  report is a valid report) and filter in the job's `if`.
- A **stale or superseded run is a clean exit 0**: when the PR no longer has
  `workflow_run.head_sha` as its head, the reviewed script exits 0 without
  commenting, because a newer run owns the comment now. That decision belongs
  to the script, not the checker: the job still downloads and runs the script,
  and the script is what exits 0.

**What the checker cannot see in this mode, and what the script must do.** The
PAT is a user token, and the artifact, including `pr-number.txt`, is controlled
by the PR's author. A fork can push a victim PR's public head commit to its own
fork and open a PR there: a script that only compares the artifact's PR head
commit with `workflow_run.head_sha` is then passed a victim's PR number by an
artifact it cannot trust. The checker pins **who runs the script, not what it
does**; the schema script owns all of this validation, and the checker cannot
see any of it:

- **Resolve the PR itself.** Find the PR from `workflow_run.head_sha` (read the
  event payload at `GITHUB_EVENT_PATH`; for example `GET
  /repos/{repo}/commits/{sha}/pulls`), never from the artifact's
  `pr-number.txt`. The artifact may be read for the report, never for the
  target.
- **Bind the PR to the producing run.** Require the resolved PR to be open, and
  its `head.repo.full_name` and `head.ref` to equal
  `workflow_run.head_repository.full_name` and `workflow_run.head_branch`. A
  commit shared with another repository's PR then names no PR here.
- **Render from validated fields.** Build the comment from validated
  structured fields with a size cap and mentions neutralized (for example by
  breaking `@` handles and `#` references). Never post artifact markdown
  verbatim. Constrain every path the script reads under `EVIDENCE_DIR`.
- **Exit 0 on a stale run.** If the PR's head commit is no longer
  `workflow_run.head_sha`, or no open PR resolves, exit 0 without commenting.
  A missing artifact still fails closed (above).

This is the same accepted exception as the `pull_request` reviewed script: the
checker does not make the script, its dependencies or hostile evidence safe.

**Prepared Release assets.** Release assets reach a Release through exactly
one command, `release-intent publish-release`, built in the publish job from a
pinned infra commit. It creates the tag's release as a draft, uploads every
file of the asset directory to that draft by release id, verifies the draft is
exactly the local manifest (each file's name, size and SHA-256, compared with
GitHub's per-asset `digest`; nothing missing, nothing extra), publishes it by
id and verifies the published release again (and that it is immutable, with
`--require-immutable`). Everything goes by release id, never by tag lookup.
There is no `gh` step, no jq, and no release-upload action. The publish job is
exactly these five steps, in this order, none with an `if` or a
`continue-on-error` key:

1. **Tool checkout**: `actions/checkout@<40-hex>` with
   `repository: peasant-labs/infra`, `ref: <40-hex>`, `path: <dir>`,
   `persist-credentials: false` and optionally `sparse-checkout: tools/release`.
2. **setup-go**: `actions/setup-go@<40-hex>` with
   `go-version-file: <dir>/tools/release/go.mod` and `cache: false`.
3. **Build**: `go build -C <dir>/tools/release -o "${RUNNER_TEMP}/release-intent" ./cmd/release-intent`
   with `GOWORK: "off"` in that step's own env. Steps 1-3 are the tag-verify
   job's shapes, and the build runs before the untrusted artifact arrives.
4. **Download** the sole `release-dist` upload from the credential-free `build`
   job into `dist`, with no checkout after it. The job needs `build` and the
   tag verifier. Every upload-artifact name in the workflow is literal, so a
   different job cannot alias `release-dist`.
5. **Publish**, with `GH_TOKEN: ${{ github.token }}` in its env, on one line:

   ```sh
   "${RUNNER_TEMP}/release-intent" publish-release --tag "$TAG" --repo "$GITHUB_REPOSITORY" --assets dist/assets --notes dist/release-notes.md --prerelease "$PRERELEASE" --latest "$LATEST" [--require-immutable]
   ```

   `TAG` maps from `${{ github.ref_name }}`. `--assets` and `--notes` are
   literal paths under `dist`, the notes outside the asset directory, which
   holds only flat regular files. `PRERELEASE` and `LATEST` read the same
   needed job's declared `prerelease` and `latest` outputs, or a comparison of
   another output of that job that exactly matches how the job declares them
   (schema's guard `kind`). The checker binds the values to the declared
   outputs; it does not verify how the job computes them.

**One publish run per tag.** Two runs overlapping on one tag would each
create, verify and publish their own release. The workflow or the publish job
sets `concurrency` with a `group` keyed only on the triggering tag and a
written-out `cancel-in-progress: false`:

```yaml
concurrency:
  group: release-${{ github.ref_name }}   # or release-${{ github.ref }}
  cancel-in-progress: false
```

Every `concurrency` the workflow or the job sets must say
`cancel-in-progress: false`: a cancelled publish stops between its upload and
its cleanup and leaves its draft behind. Schema and peasant already set
`release-${{ github.ref }}` at the workflow level, so their migration keeps it.

What the command does on each path (`tools/release/README.md` has the
details):

- It lists every release of the repository, drafts included, page by page,
  and fails closed (`release-list-truncated`) if the list does not end within
  the page cap. Any draft for the tag, which this run did not create, fails
  (`draft-exists`) with the by-id delete command for each; the command never
  deletes what it did not create.
- A published release for the tag is the rerun path: it is accepted unchanged
  (`state=already-published`, exit 0) only when it is exactly the manifest;
  otherwise `published-release-incomplete` or `published-release-differs`:
  fix forward with a new tag.
- With no release, it checks the tag exists (`tag-missing` otherwise), creates
  the draft, uploads, verifies, publishes and verifies. On a failure before
  publish, it reads the release back and never sends an automatic DELETE: if
  it is still a draft, it prints the id and by-id delete command for a
  maintainer to delete by id. A failure after the publish changes nothing: a
  published release is immutable, fix forward.

Notes-only release edits that name no assets, such as
`gh release edit "$TAG" --notes-file <file> --prerelease=... --latest=...`, are
unchanged by this rule.

Why one process: the `gh` flow it replaces created the draft, then looked the
release up by tag in separate steps, and checked only that the asset count was
not zero. A partial upload passed, and when a tag has only drafts GitHub's tag
lookup returns the oldest draft. Working by release id, and comparing the
manifest the same process computed, removes both.

History. Schema GitHub Releases v0.55.0 through v0.57.1 were published
immutable with no assets. In run 44295390680, `gh release create --draft`
made draft 449898429 at 11:37:06. `softprops/action-gh-release`, which finds a
release only by paging the list of releases, did not see that draft; it made a
second draft, 449898580, at 11:37:13 and uploaded 349 assets to it. At
11:37:16 `gh release edit "$TAG" --draft=false` published the empty one: when
a tag has only drafts, GitHub's tag lookup returns the oldest draft. The last
good release, v0.54.0, used one `gh release create "$TAG" ... <assets>`.

The build verifies `checksums.txt` before uploading it with the assets; this
is a consumer workflow obligation, not a cryptographic signature. A compromised
build can still provide malicious bytes: this split confines credentials, not
the trustworthiness of the build.

Bot branches sit under `automation/`, which the release config enforces, so no
bot branch can name the default branch.

**What the bot PRs may contain.** The release and cut-release branches are
built by the job without a credential and land unreviewed, so `check-title`
judges each bot PR by what that bot writes. The release PR may change the
changelog, `protected_paths`, `freeze_outputs`, and the protected field of each
version file. A version file may change only in its protected field; config
patterns that match version files or the changelog are refused. Other paths
are `release-content-scope`. The title guard
cannot see the freeze plan; commit preparation requires it before carrying
`freeze_outputs`. The cut-release PR is one empty commit and may change no
path. A `protected_paths` entry is forbidden to content PRs; `freeze_outputs`
alone does not protect a path.
