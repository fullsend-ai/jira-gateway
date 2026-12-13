# Operations

This page is for whoever runs the gateway: what it logs, how much memory it needs, how the
pre-flight cache behaves, what it does not protect against, and how to fix common problems.
Release checks for maintainers come last. Start with
[Logs and audit events](#logs-and-audit-events): every answer to "why was this call refused?" is
in the request log line's `reason`.

New to a term such as grant, JQL or pre-flight? See [Terms](../README.md#terms).

## Logs and audit events

The gateway writes one JSON line per event on stdout; Cloud Logging reads `severity`. Each process
has a random `instance` id.

| `message` | Severity | When | Fields |
|---|---|---|---|
| `started` | INFO | The server is listening | `detail`: address and grant count |
| `stopped` | INFO | Shutdown after SIGINT or SIGTERM | |
| `request` | INFO (allowed) or WARNING (denied) | Every call except `/healthz` | `repository`, `run_id`, `method`, `path`, `decision`, `reason`, `code`, `preflight_calls`, `upstream_status`, `status`, `latency_ms`, `jql_sha256` |
| `token_fetch` | INFO, or ERROR unless `ok` | The gateway fetched an Atlassian token | `client` (`read` or `write`), `outcome`, `token_endpoint_status` |
| `grants_fetch` | INFO, or WARNING unless `ok` or when `emptied` | Each dynamic grant fetch | `trigger` (`startup` or `refresh`), `outcome`, `projects`, `grants`, `skipped`, `emptied` |
| `grants_skip` | WARNING | A grant entry, or a whole property, is malformed | `detail`: the project key and a fixed reason, never the value. One property logs at most five entries one by one, then one line for the rest |
| `grants_stale` | ERROR | The dynamic table passed its maximum age (logged once per stale period) | `detail` |

Example lines:

```json
{"severity":"INFO","message":"request","time":"...","instance":"a60f03cdbb6e6427","repository":"example-org/example-repo","run_id":"1234567890","method":"GET","path":"/ex/jira/{cloudId}/rest/api/3/issue/{key}","decision":"allow","preflight_calls":1,"upstream_status":200,"status":200,"latency_ms":143}
{"severity":"WARNING","message":"request","time":"...","instance":"a60f03cdbb6e6427","repository":"example-org/example-repo","run_id":"1234567890","method":"POST","path":"/ex/jira/{cloudId}/rest/api/3/search/jql","decision":"deny","reason":"jql outside the accepted grammar","code":"jql_grammar","preflight_calls":0,"status":403,"latency_ms":0,"jql_sha256":"..."}
{"severity":"INFO","message":"token_fetch","time":"...","instance":"a60f03cdbb6e6427","client":"read","outcome":"ok","token_endpoint_status":200}
{"severity":"INFO","message":"grants_fetch","time":"...","instance":"a60f03cdbb6e6427","trigger":"startup","outcome":"ok","projects":12,"grants":3,"skipped":0}
```

What the fields mean and what is never logged:

- `path` is the route template, never the raw path. A call refused before a route matched (for
  example with no token) logs `"path":"unmatched"`.
- `reason` is a fixed internal reason, finer than `code`. For example `no grant for caller`,
  `pre-flight: issue not confirmed in grant` or `write level required for the issue's project`.
- `decision` is `allow` once the call was forwarded upstream, even if Jira's answer then turned
  into an error.
- The log has no field for tokens, client values, bodies, JQL text or property values. A search
  logs only the SHA-256 of its JQL.
- `token_fetch` outcomes: `ok`, `rejected` (the token endpoint answered 400, 401 or 403),
  `error_status`, `transport_error`, `bad_response`, `credential_file_unreadable`, `encode_failed`,
  `request_failed`.
- `grants_fetch` outcomes: `ok`, `auth` (the read client was refused), `unavailable` (transport
  error, timeout, 429, 5xx, redirect or another status), `bad_response` (an unreadable page, or
  more than 200 pages). A successful fetch that dropped every grant logs `"emptied":true`.

`GET /healthz` needs no token and calls neither Jira nor Atlassian, so it only proves the process
is up. To see the dynamic table's state, read the `grants_fetch` counts and the `grants_skip`
events.

## Memory budget

Each instance runs with `GOMEMLIMIT` at 80% of its memory (the deploy script sets it), so the Go
garbage collector works harder before the container limit is reached.

The budget is 12 copies of a maximum-size response for every request in flight:
`12 x CONCURRENCY x MAX_RESPONSE_BYTES + 32 MiB <= GOMEMLIMIT`. `deploy/render.py` checks it. With
the defaults: 12 x 10 x 3 MiB + 32 MiB = 392 MiB, within 409 MiB (80% of 512 MiB).

The budget is per instance. Each instance also holds its own grant table and pre-flight cache, so
`MAX_INSTANCES` scales total memory and Jira calls, not the budget. `CONCURRENCY` is what an
instance must fit. With `MIN_INSTANCES=0` the service scales to zero, and the first call after
idle waits for a cold start and, in dynamic mode, the first grant fetch; a production gateway
usually sets `MIN_INSTANCES=1`.

Where 12 comes from: reading a body can hold up to 2 copies while the buffer grows, and the filter
allocates about 3 more. `TestStripMemoryBudget` pushes a 3 MiB search page of issues with long
descriptions through the filter with the garbage collector off, and asserts it allocates at most
12 times the body. Run here:

```console
$ go test -count=1 -v -run TestStripMemoryBudget ./internal/respfilter/ | grep allocated
    respfilter_test.go:250: body 3138501 bytes, allocated 8266384 bytes while filtering (2.6x)
```

`filter_slots` (default 2) also bounds how many responses are filtered at once. A request that
finds no free slot within 5 s gets `503 {"code":"upstream_error","error":"gateway busy"}`. Raise
`FILTER_SLOTS` only within the memory budget.

## Pre-flight cache

Each instance keeps a positive cache of "on cloud C, `KEY-n` is issue N in project P" for
`preflight_cache_seconds` (default 60, at most 300; 0 disables it). Only read routes use it: every
write route asks Jira.

- The cache holds only that fact, not grant decisions. Every hit is checked again against the
  caller's grant.
- Refusals, errors and timeouts are never cached, and neither is the comment check.
- It holds at most 10,000 entries and is cleared when full.

**Cost.** A pre-flight is one extra upstream call per issue key per call on a cache miss or a write
(an `issueLink` has two keys), plus one per comment edit or delete. A poll cycle that reads N
issues' comments and changelog makes about N pre-flight calls per 60 s. Each request log line has
a `preflight_calls` count.

## Token handling

- The upstream token is replaced at half its lifetime or 5 minutes before expiry, whichever is
  sooner. A Jira 401 triggers one refresh and one retry.
- The OAuth client files are read on every token fetch, so a rotated Secret Manager mount is picked
  up without a restart.

## Known limits

- **Project admins mint grants.** With dynamic grants, anyone who can **Administer Projects** on a
  project in the site can grant a repository access to that project. That is the design: the
  property only ever names repositories, never another project, and the caller still needs a
  matching GitHub OIDC token. The Jira service account's project access is the backstop: one account
  covers the union of all grants, so give it only the projects that should be reachable.
- **Grant changes lag at most a refresh.** A new or removed property is picked up within
  `grants_refresh_seconds`. Until then the last good table is served, for at most 3 refresh
  intervals (at least 3 minutes). After that every call gets 503 until a fetch succeeds.
- **The refresh timer needs CPU between requests.** It runs in the background, not inside a
  request. On a platform that gives an instance CPU only while it serves a request, the refresh
  stalls, the table passes its maximum age and every call gets 503. The deploy script therefore
  deploys dynamic mode with `--no-cpu-throttling`. If you deploy another way, keep CPU allocated
  for the life of the instance.
- **Free text and custom fields pass through.** Comment bodies, descriptions, summaries, label
  values and custom field values in allowed calls and responses are not inspected. They can name
  or quote issues in other projects. What limits that is the service account's own Jira project
  access: give it access only to granted projects, with separate read and write OAuth clients.
- **Query parameters are coupled to the client.** A new parameter gets 403 until the gateway allows
  it; see the [allowlist](api.md#query-parameters).
- **Project-key aliases.** A project clause value and `/project/{key}/role` compare the key as
  written. If Jira also resolves an old (renamed) project key, or a project name equal to a granted
  key, Jira's resolution decides; the service account's project access is the backstop. Issue keys
  are pre-flighted; project keys are not.
- **GitLab poll property keys** (containing `/` or `:`) and `GET /status/{name}` with `'` or `/`
  in the name are refused. GitLab-hosted runs are out of scope for now.
- **Narrow write bodies.** `PUT /issue/{key}` accepts only label adds and removes, `POST /issue`
  only the fields fullsend sends, transitions only `resolution`. Other edits get 403.
- **Path forms** are refused rather than cleaned, but a front end may clean them first.
- **Changelog items** other than the `labels` and `status` system fields are dropped, custom
  fields with those names included. An item must have a matching `fieldId`, or no `fieldId` and
  `fieldtype` `jira`. Entries stay so paging does not shift.
- **A moved issue stays readable under its old key for a while.** Reads whose response is not
  checked for the issue key (comments, changelog, transitions, properties) rely on the cached
  pre-flight, and Jira still resolves the old key to the moved issue. So for up to
  `preflight_cache_seconds` after a move out of a granted project, those reads still succeed under
  the old key. `GET /issue/{key}` checks the key in the response and is refused at once; writes
  always pre-flight. Set `preflight_cache_seconds` to 0 to close the window, at the cost of one
  pre-flight per read.
- **Walk bounds.** A fetch walks at most 200 pages of 50. A site with more than 10,000 browsable
  projects, or a walk that takes longer than 60 seconds, fails the fetch: fatal at startup, and at
  refresh the last good table is kept until it is stale.
- **Large property pages.** 50 properties at Jira's 32,768-character cap fit the 3 MiB response
  cap, but multi-byte or heavily escaped values can exceed it. A page over the cap fails the whole
  fetch, not just one project.
- **Projects deleted mid-walk.** The walk pages by offset in key order. A project deleted between
  two pages shifts the later ones by one, so one project can be missed until the next refresh.
- **One shared rate limit.** Every granted repository shares the service account's Jira rate limit,
  and pre-flights add to it.

## Troubleshooting

| Error code or event | Cause | Fix |
|---|---|---|
| `"code":"unauthenticated"` on every call | Wrong audience, an expired token, or the token in another header | Request the OIDC token with the gateway's audience, send it as `Authorization: Bearer`, refresh it before its `exp` |
| `"code":"not_granted"` | See [grants troubleshooting](grants.md#troubleshooting) | Read the request line's `reason` |
| `"code":"jql_grammar"` | The poll query is wider than the grammar | Simplify `tracker.jira.poll.query` to the [grammar](api.md#jql-grammar) |
| `"code":"query_not_allowed"` | The client sent a parameter the gateway does not list | Add it to the route in `internal/policy` |
| `"code":"upstream_auth"` | The OAuth client files are wrong or the token endpoint refused them | Check the `token_fetch` line's `outcome` and `token_endpoint_status` |
| `"code":"upstream_error"` with `Retry-After` on an issue call | Jira rate-limited the pre-flight | Retry after the given seconds |
| `503` with `"error":"gateway busy"` | All filter slots busy for 5 s | Retry; raise `FILTER_SLOTS` only within the memory budget |
| `grants_fetch` warnings, grants still served | A refresh failed (Jira down, rate limited) and the last good table is in use | The next tick retries. The line's `outcome` says why: `auth` (the read client was refused), `unavailable` (transport error, timeout, 429, 5xx, redirect or another status) or `bad_response` (an unreadable page, or more than 200 pages). See [Logs and audit events](#logs-and-audit-events) |
| `grants_fetch` with `"emptied":true`, then `not_granted` on every call | A successful fetch found no grant at all, so the gateway installed an empty table | Check the read client's project access and that the properties use the gateway's property key. Grants come back at the next fetch that finds them |
| `503` with `"error":"grants unavailable"`, `grants_stale` event | Refreshes failed for 3 intervals; the table is too old to trust, or the instance had no CPU between requests so the timer never ran | Fix what the `grants_fetch` warnings say. Calls work again after the next successful fetch |
| Startup exits with `grants fetch from cloud ...` | The startup fetch failed: Jira unreachable, the read client refused, or the walk broke | Check the read client's secret mounts and the site |
| `grants_skip` warnings | A grant entry, or a whole property, is malformed | Fix the value (`GET /rest/api/3/project/{projectKey}/properties/{propertyKey}` shows it). A malformed entry holds back only its own grant; a malformed property holds back every grant in it |

## For maintainers: before a release

Run each fuzz target for at least 60 s. `make fuzz-smoke` runs each for `FUZZTIME` (default 5 s).
Run here with the default:

```console
$ make fuzz-smoke
fuzz ./internal/jql:FuzzValidate
...
ok  	github.com/fullsend-ai/jira-gateway/internal/jql	6.192s
fuzz ./internal/policy:FuzzParseRequestURI
...
ok  	github.com/fullsend-ai/jira-gateway/internal/policy	6.234s
fuzz ./internal/respfilter:FuzzSearchFilter
...
ok  	github.com/fullsend-ai/jira-gateway/internal/respfilter	6.184s
fuzz ./internal/strictjson:FuzzParse
...
ok  	github.com/fullsend-ai/jira-gateway/internal/strictjson	6.179s
```

For a release, use `make fuzz-smoke FUZZTIME=65s`. Not run here at that length.
