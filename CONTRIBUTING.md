# Contributing

## Build and test

Use the Go version in [go.mod](go.mod). Install [pre-commit](https://pre-commit.com/).

```sh
pre-commit install
```

Run these checks before you open a pull request.

```sh
pre-commit run --all-files
go mod verify
go test -race -shuffle=on ./...
go build -o bin/ ./cmd/...
```

Check the lockfile after you change a workflow action reference.

```sh
gh actions-lock --verify-local .github/workflows/ci.yaml .github/workflows/pr.yaml
```

## Pull requests

Limit each pull request to one change. Keep the `What` and `Why` headings in the [pull request template](.github/PULL_REQUEST_TEMPLATE.md).

Format commit messages and pull request titles with [Conventional Commits](https://www.conventionalcommits.org/) (`feat: validate workflow names`). Name branches `<type>/<kebab-case>` (`feat/validate-workflow-names`).
