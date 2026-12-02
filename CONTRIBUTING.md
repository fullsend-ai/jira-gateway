# Contributing to jira-gateway

Thanks for helping. This page covers the tools you need, the checks to run before you open a
pull request, and the rules for commit messages.

## Prerequisites

| Tool | Version | Install |
|---|---|---|
| Go | 1.27.4 (from `mise.toml`) | `mise install` in the repo, or any Go 1.27.4 |
| golangci-lint | v2.15.0 | `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0` |
| govulncheck | v1.10.0 | `go install golang.org/x/vuln/cmd/govulncheck@v1.10.0` |
| pre-commit | 4.7.0 | `pip install pre-commit==4.7.0` |
| Python 3 | 3.12 or later | for the deploy script tests |
| podman | any recent | for `make image` |

Then install the hooks once per clone:

```console
pre-commit install
```

## Make targets

Run `make help` for the full list. The ones you need most:

| Target | What it runs |
|---|---|
| `make check` | golangci-lint, `go vet`, the `go mod tidy` check and all tests |
| `make test` | `go test -race ./...` and the deploy Python tests |
| `make fuzz-smoke` | each fuzz target for `FUZZTIME` (5s by default) |
| `make vuln` | govulncheck on the built binary |
| `make image` | `podman build` of the `Containerfile` |
| `make pre-commit` | every pre-commit hook on all files |
| `make ci` | everything CI runs: pre-commit, tests, fuzz smoke, govulncheck, image build |

Before you push, run `make check` and `make pre-commit`. Run `make ci` when you touch the
`Containerfile`, `go.mod` or a fuzz target.

To fuzz one target for longer:

```console
go test -run='^$' -fuzz='^FuzzValidate$' -fuzztime=1m ./internal/jql
```

## Commit messages

Commits follow [Conventional Commits](https://www.conventionalcommits.org/). The `commit-msg`
hook and the PR title check enforce this with `.gitlint`.

- **Subject:** `type(optional-scope): description`, at most 100 characters. Types: `feat`,
  `fix`, `refactor`, `docs`, `test`, `chore`, `ci`, `perf`, `build`, `style`. Add `!` after
  the type for a breaking change.
- **Body:** say why, not only what. Wrap lines at 80 columns.
- **Sign-off (DCO):** commit with `git commit -s`. The `Signed-off-by` line certifies that
  you may contribute the change under the Apache-2.0 licence. When you direct an AI agent
  locally, you sign off: you are the one certifying. Autonomous agent commits made under a
  bot identity do not sign off; the person who merges the pull request takes responsibility.
- **AI attribution:** when an AI tool helped, add an `Assisted-by:` trailer naming the
  model and, if more than one helped, its role. For example `Assisted-by: Claude`, or
  `Assisted-by: Gemini (fix), Claude (review)`. Do not use `Co-Authored-By` for AI tools.

## Pull requests

- Keep one logical change per pull request. The PR title follows the same commit rules,
  because squash merges use it as the commit subject.
- Link the issue the change addresses.
- Add or update tests for every change in behaviour. Never weaken or delete a test to make
  it pass.
- CI must be green: lint, tests, fuzz smoke, govulncheck and the image build.
- A Writer or a maintainer, as listed in `CODEOWNERS`, reviews and merges.

## Security-sensitive changes

The gateway swaps a CI token for a Jira credential, so most changes touch its security
boundary. For any change to authentication, grants, the route allowlist, JQL parsing or
response filtering:

- **Tests first.** Write the test that shows the new request is allowed, and the tests that
  show nearby requests are still denied, before you change the code.
- **Deny by default.** A new route, field or query parameter is refused until a rule allows
  it explicitly.
- Use example values only (`example-org/example-repo`, placeholder cloud ids, fake issue
  keys, signing keys from `internal/testissuer`). Never commit real site names, project ids
  or credentials.

To report a vulnerability, see [SECURITY.md](SECURITY.md). Do not open a public issue.
