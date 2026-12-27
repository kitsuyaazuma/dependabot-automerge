# Dependabot auto-merge

Merge Dependabot pull requests from the same repository into the default branch. Every commit must be a verified Dependabot commit.

## GitHub App

1. Install a private GitHub App owned by your organization on the repository. Grant read access to checks and pull requests. Grant write access to contents. Grant read access to Actions only if you list workflow filenames in `checks`.
2. Set the Actions variable `DEPENDABOT_AUTOMERGE_APP_CLIENT_ID` to the App client ID.
3. Add a [workload federation policy](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/creating-a-workload-federation-policy-for-a-github-app) for this workflow on the default branch. Allow every event listed under `on:`.

If the repository requires reviews, grant bypass access to the App on the review ruleset only. Keep required CI checks in a separate ruleset.

## Workflow

Save this workflow as `.github/workflows/dependabot-automerge.yaml`. Replace `<commit-sha>` with a commit SHA of this action.

List every `pull_request` workflow name that must complete before merge in `workflow_run.workflows`. If another workflow or an external check finishes later, `workflow_run` does not trigger again for that check.

```yaml
name: Dependabot auto-merge

on:
  workflow_run:
    workflows:
      - CI
    types:
      - completed
    branches:
      - dependabot/**
  workflow_dispatch:

permissions:
  contents: read
  id-token: write

concurrency: dependabot-automerge

jobs:
  merge:
    if: >-
      github.ref == format('refs/heads/{0}', github.event.repository.default_branch) && (github.event_name == 'workflow_dispatch' ||
        (github.event.workflow_run.event == 'pull_request' &&
         github.event.workflow_run.conclusion == 'success' &&
         github.event.workflow_run.head_repository.full_name == github.repository))
    runs-on: ubuntu-latest
    timeout-minutes: 5
    steps:
      - uses: actions/create-github-app-token@acaece7d8da19e4b5d04e168913c70a76932682e # v3.5.0
        id: app-token
        with:
          client-id: ${{ vars.DEPENDABOT_AUTOMERGE_APP_CLIENT_ID }}
          permission-checks: read
          permission-pull-requests: read
          permission-contents: write
      - uses: kitsuyaazuma/dependabot-automerge@<commit-sha>
        with:
          token: ${{ steps.app-token.outputs.token }}
          allowed-update-types: minor patch
```

<details>
<summary>Triggers for multiple workflows, external checks, or no CI</summary>

### Multiple GitHub Actions workflows

List every `pull_request` workflow name (the top-level `name:` value of each workflow file) in `workflow_run.workflows`. For `checks: required`, list every workflow that reports a required check. For workflow filenames in `checks`, list the matching workflow name for each filename.

### External checks

GitHub does not trigger `check_suite` for GitHub Actions runs, so keep `workflow_run`. Add `check_suite` (`types: [completed]`) or `schedule` to trigger after external checks complete. Update both the job `if:` condition and the workload federation policy to allow each added event.

### Repositories without CI

With `checks: none`, `workflow_run` never triggers without another workflow. Use `schedule` and `workflow_dispatch` instead.

```yaml
on:
  workflow_run:
    workflows:
      - CI
      - PR checks
    types:
      - completed
    branches:
      - dependabot/**
  check_suite:
    types:
      - completed
  schedule:
    - cron: "0 * * * *"
  workflow_dispatch:
```

When you add `check_suite` or `schedule`, update the job `if:` condition to allow those events on the default branch:

```yaml
if: >-
  github.ref == format('refs/heads/{0}', github.event.repository.default_branch) && (github.event_name == 'workflow_dispatch' ||
    github.event_name == 'schedule' ||
    (github.event_name == 'check_suite' &&
      github.event.check_suite.conclusion == 'success' &&
      startsWith(github.event.check_suite.head_branch, 'dependabot/')) ||
    (github.event.workflow_run.event == 'pull_request' &&
      github.event.workflow_run.conclusion == 'success' &&
      github.event.workflow_run.head_repository.full_name == github.repository))
```

</details>

<details>
<summary>Multiple repositories from a central workflow</summary>

Install the GitHub App on the central repository and each target repository. Set `DEPENDABOT_AUTOMERGE_APP_CLIENT_ID` and the workload federation policy (`schedule` and `workflow_dispatch`) on the central repository only. On each target repository that requires reviews, grant bypass access to the App on the review ruleset only.

Use `checks: required` or `checks: all` when target repositories have different CI workflows. Put repositories with different `checks` modes in separate steps. For `actions/create-github-app-token`, pass `owner` and repository names (without the owner), or omit `repositories` for all installed repositories. Pass `owner/repository` values to this action.

```yaml
name: Dependabot auto-merge

on:
  schedule:
    - cron: "0 * * * *"
  workflow_dispatch:

permissions:
  contents: read
  id-token: write

concurrency: dependabot-automerge

jobs:
  merge:
    if: >-
      github.ref == format('refs/heads/{0}', github.event.repository.default_branch) && (github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')
    runs-on: ubuntu-latest
    timeout-minutes: 5
    steps:
      - uses: actions/create-github-app-token@acaece7d8da19e4b5d04e168913c70a76932682e # v3.5.0
        id: app-token
        with:
          client-id: ${{ vars.DEPENDABOT_AUTOMERGE_APP_CLIENT_ID }}
          owner: ${{ github.repository_owner }}
          repositories: |
            repo-a
            repo-b
          permission-checks: read
          permission-pull-requests: read
          permission-contents: write
      - uses: kitsuyaazuma/dependabot-automerge@<commit-sha>
        with:
          token: ${{ steps.app-token.outputs.token }}
          repositories: |
            example-org/repo-a
            example-org/repo-b
          checks: required
          allowed-update-types: minor patch
```

</details>

## Inputs

Separate multi-value inputs with spaces or newlines.

- `token`: GitHub token with read access to pull requests and write access to contents. Also grant read access to checks (for `all` or `required`) or Actions (for workflow filenames).
- `checks`: Checks required before merge (default: `all`). Use `all`, `required`, `none`, or `pull_request` workflow filenames. Do not mix keywords with filenames.
- `merge-method`: `merge`, `squash` (default), or `rebase`. The repository must allow the selected method.
- `allowed-groups`: Dependabot groups to merge. Omit to allow grouped and ungrouped updates.
- `allowed-update-types`: `major`, `minor`, or `patch`. Every update must match. The action skips pull requests without readable commit metadata.
- `repositories`: Target repositories in `owner/repository` format. Omit to target the current repository. When set, the action reads each repository's default branch from the GitHub API.

<details>
<summary>Check modes and required token permissions</summary>

| `checks` value | Evaluated checks | Extra token permission | Behavior when 0 checks exist |
| --- | --- | --- | --- |
| `all` (default) | All latest check runs on the head commit (`success`, `skipped`, or `neutral`) | `checks: read` | Waits (does not merge) |
| `required` | Branch ruleset `required_status_checks` (`context` and `integration_id`) | `checks: read` | Fails with an error |
| `*.yml` / `*.yaml` | Latest `pull_request` run for each workflow filename (`success`) | `actions: read` | Waits (does not merge) |
| `none` | None (still checks commit signatures, groups, and update types) | None | Merges if other rules pass |

</details>
