# AGENTS.md

Rules for AI agents working in this repository. Human contributors: see
[CONTRIBUTING.md](CONTRIBUTING.md).

## What this is

jira-gateway is a small Go service that lets a CI run call Jira Cloud without any Jira secret
in the repository. It verifies the run's OIDC token, checks the call against the caller's
grant and a fixed route allowlist, and forwards it with an OAuth credential only the gateway
holds. Grants live in a Jira project property, or a static file for tests.

## Invariants you must not break

- **Deny by default.** Every route, query parameter and body key is refused unless a rule
  allows it explicitly. Never add a catch-all or pass-through.
- **Never forward the caller's token upstream.** Upstream calls use only the gateway's own
  OAuth credential.
- **No route may write project properties.** Grants are stored there; a write route would let
  a caller grant itself access.
- **Property text is never logged.** Log keys, ids and hashes, never property values, tokens
  or credentials.
- **Tests are never weakened to pass.** Do not delete, skip or loosen a test. Fix the code, or
  stop and report.
- **Example values only in docs and tests.** Use `example-org/example-repo`, placeholder cloud
  ids, fake issue keys and `internal/testissuer`. Never write real site names, project ids,
  account ids or credentials.

For security-sensitive changes (auth, grants, policy, JQL, response filtering), write the deny
tests first.

## Before you commit

Use Go 1.27.5 (`mise install`, or `GOTOOLCHAIN=go1.27.5`). Run:

```console
make check        # golangci-lint, go vet, go mod tidy check, all tests
make pre-commit   # every pre-commit hook on all files
```

Also run `make fuzz-smoke` when you change a package with a fuzz target, and `make image` when
you change the `Containerfile`, `go.mod` or `go.sum`. `make ci` runs all of it.

## Commit rules

- Conventional Commits subject, at most 100 characters. Types: `feat`, `fix`, `refactor`,
  `docs`, `test`, `chore`, `ci`, `perf`, `build`, `style`.
- Body lines at most 80 columns. One logical change per commit.
- Sign off with `git commit -s` when a person directs your session; autonomous bot commits do
  not sign off. See [CONTRIBUTING.md](CONTRIBUTING.md#commit-messages).
- End with an `Assisted-by:` trailer naming the model, for example `Assisted-by: Claude`. Do
  not add `Co-Authored-By` lines for AI tools.
- Stage the files you changed by name. Never skip hooks with `--no-verify`.
