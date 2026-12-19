# Dependabot auto-merge

Merge Dependabot pull requests from the same repository into the default branch. Every commit must be a verified Dependabot commit.

## GitHub App

1. Install a private GitHub App owned by your organization on the repository. Grant read access to checks and pull requests. Grant write access to contents. Grant read access to Actions only if you list workflow filenames in `checks`.
2. Set the Actions variable `DEPENDABOT_MERGE_APP_CLIENT_ID` to the App client ID.
3. Add a [workload federation policy](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/creating-a-workload-federation-policy-for-a-github-app) for this workflow on the default branch. Allow `workflow_run` and `workflow_dispatch`.

If the repository requires reviews, grant bypass access to the App on the review ruleset only. Keep required CI checks in a separate ruleset.

## Workflow

Save this workflow as `.github/workflows/dependabot-automerge.yaml`. Replace `<commit-sha>` with a commit SHA of this action.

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
          client-id: ${{ vars.DEPENDABOT_MERGE_APP_CLIENT_ID }}
          permission-checks: read
          permission-pull-requests: read
          permission-contents: write
      - uses: kitsuyaazuma/dependabot-automerge@<commit-sha>
        with:
          token: ${{ steps.app-token.outputs.token }}
          allowed-update-types: minor patch
```

## Inputs

Separate multi-value inputs with spaces or newlines.

- `token`: GitHub token with read access to pull requests and write access to contents. Also grant read access to checks (for `all` or `required`) or Actions (for workflow filenames).
- `checks`: Checks required before merge (default: `all`). Use `all` for all check runs, `required` for branch ruleset checks, `none` to skip checks, or `pull_request` workflow filenames.
- `merge-method`: `merge`, `squash` (default), or `rebase`. The repository must allow the selected method.
- `allowed-groups`: Dependabot groups to merge. Omit to allow grouped and ungrouped updates.
- `allowed-update-types`: `major`, `minor`, or `patch`. Every update must match. The action skips pull requests without readable commit metadata.
