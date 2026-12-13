# Design and trust model

This page explains who the gateway trusts for what, why it is built the way it is, and how it fits
with fullsend. Read it before you change a rule in `internal/policy`, the grant sources or the
deploy defaults: each decision below names what it protects.

New to a term such as OIDC token, grant, JQL or pre-flight? See [Terms](../README.md#terms).

## Trust model

The gateway sits between a CI job and Jira Cloud. Four parties feed it, and each is trusted for one
thing only.

| Party | Trusted for | Not trusted for |
|---|---|---|
| The CI OIDC token | Who is calling: `repository`, `repository_id`, `repository_owner_id`, after the signature (RS256, keys from the issuer's discovery document), `iss`, `aud`, `exp` and `nbf` check out | Anything about what the caller may do |
| The grant (a project property or the static file) | What the caller may do: which projects, at which level, on which site | Granting a project other than the one carrying the property |
| The gateway | Enforcing the allowlist, the JQL grammar and the pre-flight, and holding the only Jira credential | Inspecting free text: comment bodies, descriptions and custom field values pass through |
| The repository's own config (`tracker.jira` in fullsend) | Nothing: it is a **request** | Widening access. The grant is the authority |

The rule: **the repository's own config is a request, the grant is the authority.** A repository
can name any project in its config. It reaches only the projects a grant gives its exact identity.
The caller's token never goes upstream, and Jira's answer to the gateway's own credential never
reaches the caller as a 401.

Behind all of this sits the Jira service account's own project access. One account covers the union
of all grants, so it is the backstop for whatever the gateway does not inspect. See
[what it may and may not do](grants.md#what-the-service-account-may-and-may-not-do).

## Using it with fullsend

fullsend reaches Jira through `tracker.jira` in a repository's config. With `auth: oidc`, the job
sends the CI system's OIDC token (GitHub Actions today) to the gateway at `api_url` instead of
using a Jira secret. The gateway keeps the path layout of Atlassian's API gateway
(`{api_url}/ex/jira/{cloudId}/rest/api/3/...`), so the client needs no other change. This needs a fullsend release that supports
`tracker.jira.auth: oidc`.

```yaml
tracker:
  jira:
    base_url: https://example.atlassian.net
    api_url: https://jira-gateway.example.com
    auth: oidc
    audience: fullsend-jira-gateway
    project: ABC
```

- `base_url` is the Jira site; `project` is the repository's Jira project.
- `api_url` is the gateway. fullsend refuses an `api_url` on an Atlassian host or on `base_url`'s
  host with `auth: oidc`, so the OIDC token never reaches Atlassian.
- `audience` must equal the gateway's `audience` setting (`AUD` in `deploy/gateway.env`).
- The job needs `id-token: write` to request the token.
- A project admin must still grant the repository; see [grants](grants.md). fullsend's poller
  needs the write level on every project in `allowed_targets`.

## Decisions

- **Grants are fetched at runtime, from project properties.** The alternative, harvesting them at
  deploy time into the config secret, keeps the gateway simpler, but then a Jira-side grant change
  needs a deploy. The fetch is small: one request per 50 projects. Startup fails closed, a refresh
  keeps the last good table up to a maximum age, and a lookup miss never fetches, so an ungranted
  caller cannot make the gateway walk Jira.
- **`grants_refresh_seconds` 0 is refused** in dynamic mode rather than meaning "never refresh".
  With no refresh the table could only go stale (and refuse) or keep revoked grants forever.
  Neither is a useful setting.
- **The property grants only its carrying project.** A property value is a map from repository
  name to that repository's ids and level. The project comes from where the property lives, so a
  project admin can never widen access to a project they do not own.
- **Ids are self-enforcing.** The caller's token must match `repository`, `repository_id` and
  `repository_owner_id`, so a property with wrong ids is a dead grant, never a wider one. The
  deploy-time `render.py --verify-ids` GitHub check is only for hand-written static files.
- **Per-project levels, checked on the resolved project.** A repository may read one project and
  write another. Write routes need the write level on the project the pre-flight resolves (or, for
  a create, on the project in the body), so the decision follows Jira's answer, not the spelling of
  the key. The key's prefix is checked first only to refuse early: a read-only caller on a write
  route costs no token or pre-flight call and gets 403, never a 502.
- **The route picks the OAuth client, not the grant.** Read routes use the read client and write
  routes the write one, pre-flights included. With one service account behind both clients,
  visibility is the same either way, and the write client is used only for write routes. A static
  table with no writable project needs no write client. Dynamic mode always does, because a
  project admin can grant write at any time.
- **A malformed entry skips only itself.** A property is a map of grant entries, each validated
  on its own, so one entry's misconfiguration denies only that entry; the property's other
  entries still load. A property that is not a strict JSON map skips its whole project. Either
  way the security effect equals failing the whole fetch (nothing malformed is granted) without
  denying everyone else's refresh, and the skip is logged as `grants_skip`.
- **Narrow JQL, no rewriting.** Wrapping a query as `project in (...) AND (...)` by concatenation is
  unsafe: `status = Open) OR (project = OTHER` escapes it. Rewriting would also change what the
  user wrote.
- **Comment-property calls are refused.** `/comment/{id}/properties/{k}` names no issue, so it
  cannot be pre-flighted. fullsend writes the property through `PUT /issue/{key}/comment/{id}` (the
  `properties` field) instead.
- **Forward with the requested key** after the pre-flight, not the resolved id, so Jira's answer
  matches what the client asked for.
- **Refuse, do not clean, odd paths.** A path that is not already clean is refused, so the gateway
  never decides on a path other than the one it was sent.
- **Token cache.** The upstream token is replaced at half its lifetime or 5 minutes before expiry,
  whichever is sooner. A Jira 401 triggers one refresh and one retry.
- **JWKS refetch.** JWKS is the issuer's published set of signing keys. A token with an unknown key
  id triggers a refetch at most once per 30 s, with concurrent misses sharing one fetch and no lock
  held during it. A token with an unknown key id inside that window waits for the next allowed
  fetch, up to 5 s and never past its own `exp`, so a real key rotation is not refused because
  forged key ids forced a fetch moments earlier. Beyond 5 s it is refused. The fetch is detached
  from the request that started it, and the window starts when an attempt completes, so a caller
  that disconnects cannot spend the window without a real fetch.

## Status

The gateway is pre-1.0. Its tests run against a fake Atlassian and a test OIDC issuer. It has not
yet been validated end to end against a live Jira site with the latest changes, so do not put it
in front of production credentials yet. The deploy script works for any GCP project; see
[deploy](deploy.md#production-checklist) before you point it at production.
