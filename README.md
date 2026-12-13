# jira-gateway

A small Go service that lets a CI run reach Jira Cloud with no Jira secret in the repository. It
was built for [fullsend](https://github.com/fullsend-ai/fullsend), the agent platform whose CI
jobs call Jira through it.

What you get:

- **No Jira secret in CI.** The job sends its CI **OIDC token** (a signed, short-lived identity
  token the CI platform issues to each job) as `Authorization: Bearer <jwt>`. Only the gateway
  holds a Jira credential. It uses OAuth **client credentials**: it signs in as a Jira service
  account with its own client id and secret, and no user is involved. The caller's token never goes
  upstream.
- **Access per repository and project.** A **grant** says which repository may reach which Jira
  projects, at `read` or `write`. A project admin can grant their own project without touching
  the gateway's deploy.
- **A narrow, deny-by-default API.** Only the calls fullsend makes are allowed, **JQL** (Jira's
  query language) queries must fit a small grammar, and every issue key is checked upstream before
  the call is forwarded.

These terms, and the others the pages use, are defined in [Terms](#terms).

## Status

Pre-1.0. The tests run against a fake Atlassian and a test OIDC issuer. The gateway has not yet
been validated end to end against a live Jira site with the latest changes, so do not put it in
front of production credentials yet. See [design](docs/design.md#status).

## How one call works

The diagram shows one allowed call on an issue key; refusals and calls with no issue key are not
shown.

```mermaid
sequenceDiagram
    participant Job as CI job
    participant GW as jira-gateway
    participant Auth as Atlassian token endpoint
    participant Jira as Jira Cloud API
    Job->>GW: Jira REST call, Authorization: Bearer (OIDC token)
    GW->>GW: verify token, find the grant, check allowlist and JQL
    GW->>Auth: client_credentials (token cached)
    Auth-->>GW: access token
    GW->>Jira: pre-flight: GET /issue/KEY?fields=project
    Jira-->>GW: issue key and project
    GW->>GW: key unchanged and project granted?
    GW->>Jira: forward the call with the gateway's token
    Jira-->>GW: answer
    GW-->>Job: answer, filtered
```

A **pre-flight** is the gateway's own lookup of an issue key: Jira follows moved issues silently,
so the gateway confirms the key still names an issue in a granted project. Calls without an issue
key skip it. Details are in the [API reference](docs/api.md#pre-flight).

## Quick start

This takes about five minutes and needs no Jira account: you build the gateway, run the tests and
validate the example deploy config. Every command below was run in this repository.

Prerequisites: `git`, `make`, Python 3.12 or later, and Go 1.27.5. `mise.toml` pins that version. With an
older Go installed, the `go` command downloads 1.27.5 by itself the first time it runs here.

1. Clone the repository (not run here: these steps were run in an existing checkout):

   ```console
   $ git clone https://github.com/fullsend-ai/jira-gateway.git
   $ cd jira-gateway
   ```

2. Build the binary:

   ```console
   $ go version
   go version go1.27.5 darwin/arm64
   $ make build
   CGO_ENABLED=0 go build -trimpath -o jira-gateway ./cmd/jira-gateway
   ```

3. Run the Go tests (with the race detector) and the deploy script tests:

   ```console
   $ make test
   go test -race -count=1 ./...
   ok  	github.com/fullsend-ai/jira-gateway/cmd/jira-gateway	1.294s
   ...
   ok  	github.com/fullsend-ai/jira-gateway/internal/auth	3.146s
   ok  	github.com/fullsend-ai/jira-gateway/internal/config	1.158s
   ok  	github.com/fullsend-ai/jira-gateway/internal/grants	1.405s
   ok  	github.com/fullsend-ai/jira-gateway/internal/jql	1.159s
   ok  	github.com/fullsend-ai/jira-gateway/internal/policy	1.185s
   ok  	github.com/fullsend-ai/jira-gateway/internal/preflight	1.163s
   ok  	github.com/fullsend-ai/jira-gateway/internal/respfilter	1.498s
   ok  	github.com/fullsend-ai/jira-gateway/internal/server	3.498s
   ok  	github.com/fullsend-ai/jira-gateway/internal/strictjson	1.121s
   ...
   ok  	github.com/fullsend-ai/jira-gateway/internal/upstream	1.188s
   python3 -m unittest discover -s deploy -p 'test_*.py'
   ...
   Ran 47 tests in 2.329s

   OK
   ```

   The Python tests also print `... overrides ...` lines on stderr; they come from
   test fixtures and are expected.

4. Render the example deploy config and validate it. `-check` reads no secret and makes no
   network call. The output file is in `deploy/out/`, which git ignores (`...` is your clone's
   path):

   ```console
   $ python3 deploy/render.py
   wrote .../deploy/out/config.json
   $ ./jira-gateway -check -config deploy/out/config.json
   config ok: dynamic grants from property fullsend.gateway.grant on cloud 00000000-0000-0000-0000-000000000000 (refresh 300s), audience fullsend-jira-gateway, issuer https://token.actions.githubusercontent.com
   ```

Success is every test `ok` and the `config ok:` line. Next, run the gateway on your machine with
a static grant ([configuration](docs/configuration.md#try-a-static-config-locally)), or deploy it
([deploy](docs/deploy.md)).

| If you see | Fix |
|---|---|
| `config: ...` from `-check` | The message names the field; see [configuration](docs/configuration.md#try-a-static-config-locally) |
| `gateway.local.env overrides ...` from `render.py` | You have a `deploy/gateway.local.env`; it changes the rendered config. Move it aside for the quick start |

## How access is granted

A grant matches a caller only when the token's `repository`, `repository_id` and
`repository_owner_id` all match. You keep grants in one of two places:

| Source | Who writes it | When a change applies |
|---|---|---|
| **Dynamic** (deploy default): a Jira project property, `fullsend.gateway.grant`, on each granted project | That project's admin, with Jira's REST API | Within one refresh, 300 s by default |
| **Static**: the `grants` array in the gateway config | The gateway operator | At the next deploy |

A project property grants only the project that carries it. The trust rule: **the repository's
own config is a request, the grant is the authority.** A repository may name any project in its
fullsend config; it reaches only what a grant gives it. The walkthrough is in
[grants](docs/grants.md), and the reasons are in [design](docs/design.md#trust-model).

## Documentation

| Page | Read it to |
|---|---|
| [docs/configuration.md](docs/configuration.md) | Look up any config field or `deploy/gateway.env` key, or run the gateway locally |
| [docs/grants.md](docs/grants.md) | Grant a repository access to a project, and check that it worked |
| [docs/api.md](docs/api.md) | See which calls are allowed, the JQL grammar, and what each error code means |
| [docs/deploy.md](docs/deploy.md) | Deploy to Cloud Run with `deploy/deploy.sh`, and roll back |
| [docs/operations.md](docs/operations.md) | Read the logs, size memory, and know the limits |
| [docs/design.md](docs/design.md) | Understand the trust model, the decisions, and the fullsend settings |

## Using it with fullsend

A repository points fullsend's Jira client at the gateway in its `tracker.jira` config:

```yaml
tracker:
  jira:
    base_url: https://example.atlassian.net
    api_url: https://jira-gateway.example.com
    auth: oidc
    audience: fullsend-jira-gateway
    project: ABC
```

The job needs `id-token: write`. More in [design](docs/design.md#using-it-with-fullsend).

## Terms

| Term | Meaning |
|---|---|
| **OIDC token** | A signed, short-lived identity token the CI system issues to each job (GitHub Actions today). Its claims name the job's repository. The gateway checks it and never sends it upstream |
| **audience** | The `aud` value the job asks for when it requests its OIDC token. It must equal the gateway's `audience` setting, so a token minted for another service is refused |
| **grant** | A rule that lets one repository reach named Jira projects at `read` or `write`. It lives in a Jira project property or the static config. See [grants](docs/grants.md) |
| **client credentials** | The OAuth sign-in the gateway uses toward Atlassian: it signs in as a Jira service account with its own client id and secret, and no user is involved. OAuth calls this a grant type; it is unrelated to the gateway's grants |
| **cloud id** | The id Atlassian gives a Jira site. Every API path carries it, as `/ex/jira/{cloudId}/...`. To find it, see [deploy prerequisites](docs/deploy.md#prerequisites) |
| **JQL** | Jira Query Language, the query text of a Jira search. The gateway accepts only a small part of it; see the [grammar](docs/api.md#jql-grammar) |
| **pre-flight** | The gateway's own lookup of an issue key before it forwards a call, to confirm the key still names an issue in a granted project. See [pre-flight](docs/api.md#pre-flight) |
| **fullsend** | The [agent platform](https://github.com/fullsend-ai/fullsend) this gateway was built for. Its Jira client is the gateway's only intended caller |

## Contributing, security and license

- [CONTRIBUTING.md](CONTRIBUTING.md): how to propose a change.
- [SECURITY.md](SECURITY.md): how to report a vulnerability. Do not open a public issue for one.
- [LICENSE](LICENSE): Apache License 2.0.
