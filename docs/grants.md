# Grant a repository access to a Jira project

This page shows you how to let one repository reach one Jira project through the gateway. A
**grant** says which repository (by name and GitHub ids) may reach which projects, at which level
(`read` or `write`). You write grants in one of two places: a Jira project property that the
project admin sets (dynamic, the deploy default), or a static file in the gateway config. Start
with [Before you start](#before-you-start), then follow the route your gateway uses.

| Your gateway config has | Route |
|---|---|
| `grants_property_key` set (the deploy default, `fullsend.gateway.grant`) | [Dynamic grants](#dynamic-grants-a-jira-project-property) |
| a `grants` array | [Static grants](#static-grants-the-config-file) |

Run `jira-gateway -check -config FILE` on the config to see which: it prints
`dynamic grants from property ...` or `N static grant(s)`.

New to a term such as OIDC token, audience, cloud id or pre-flight? See
[Terms](../README.md#terms).

## Before you start

You need the repository's GitHub ids. Run this with the GitHub CLI (not run here: it needs your
own repository):

```console
$ gh api repos/example-org/example-repo --jq '{full_name, id, owner_id: .owner.id}'
```

It prints the full name, the repository id and the owner id as numbers. Write the ids as JSON
strings, for example `"123456789"`.

## Dynamic grants (a Jira project property)

The gateway builds its table from the site's **project entity properties**: small JSON values
stored on a Jira project. Every project that carries the property grants **that project**, and
never another one, to each repository the property names, at the level its entry names.

### Prerequisites

- An Atlassian account with **Administer Projects** on the project you grant, and an API token
  for it. Setting a project property needs that permission; reading one needs **Browse
  Projects**. You create the token in your Atlassian account settings, under Security, API tokens.
- `curl`, to call Jira's REST API.
- The gateway's Jira service account (the user behind its read and write OAuth clients) is a
  member of the project. See [what the service account may do](#what-the-service-account-may-and-may-not-do).
- The property key your gateway uses. The deploy default is `fullsend.gateway.grant`.

### Steps

1. Write the property value to a file, `grant.json`. It is a map from repository to that
   repository's grant, so one property can grant several repositories on the project. Each entry
   holds exactly these three keys, shown with example values:

   ```json
   {
     "example-org/example-repo": { "level": "read", "repository_id": "123456789", "repository_owner_id": "987654321" },
     "example-org/other-repo": { "level": "write", "repository_id": "555555555", "repository_owner_id": "987654321" }
   }
   ```

   The map key is the repository's full name, `owner/name`. The gateway parses the value
   strictly. It refuses duplicate keys, including keys that differ only in ASCII case (so a
   repository appears at most once per property), values over 32,768 bytes (Jira's own cap), and
   an entry with any key other than the three above. `level` is `read` or `write`. An empty map
   grants nothing.

2. Set it on project `ABC` with Jira's REST API,
   `PUT /rest/api/3/project/{projectKey}/properties/{propertyKey}`. First read your API token into
   a shell variable; `read -rs` does not echo it, so it never lands in your shell history. Then
   send the file, with your Atlassian account's email (not run here: it needs a Jira site and
   project admin rights):

   ```console
   $ read -rs JIRA_API_TOKEN
   $ curl -s -u you@example.com:"$JIRA_API_TOKEN" -X PUT \
       -H 'Content-Type: application/json' \
       --data @grant.json \
       https://example.atlassian.net/rest/api/3/project/ABC/properties/fullsend.gateway.grant
   ```

   Jira answers `201 Created` for a new property and `200 OK` for an update.

3. Read it back:

   ```console
   $ curl -s -u you@example.com:"$JIRA_API_TOKEN" \
       https://example.atlassian.net/rest/api/3/project/ABC/properties/fullsend.gateway.grant
   ```

   Success is the property key and your value. This is the shape Atlassian's API documents, not
   captured output:

   ```json
   {"key": "fullsend.gateway.grant", "value": {"example-org/example-repo": {"level": "read", "repository_id": "123456789", "repository_owner_id": "987654321"}}}
   ```

4. Wait for the next refresh. The gateway fetches properties only on a timer, every
   `grants_refresh_seconds` (default 300 s), never on a lookup. So a new grant works, and a
   removed one stops working, within one refresh interval.

To remove a grant, delete the property
(`DELETE /rest/api/3/project/{projectKey}/properties/{propertyKey}`) or change it.

### How the fetch works

- The gateway walks `GET /rest/api/3/project/search?properties={key}&orderBy=key`, 50 projects per
  page, with the **read OAuth client**. It sees only the projects that client can browse, so the
  projects the service account is in are exactly the projects that can be granted.
- Several projects may grant the same repository identity: the entries merge, per project and
  level. Properties that name different identities never merge and never displace each other,
  even when they share a name or an id.
- A malformed entry skips only that entry with a `grants_skip` warning; the property's other
  entries still load. A property that is not a strict JSON map (or is over the size cap) skips
  its whole project. Either way, the rest of the table is still served. The gateway logs the
  first five malformed entries of a property one by one and the rest in one line,
  `N more malformed grant entries, not listed`. The `skipped` count includes all of them.
- **Startup fails closed.** If the first fetch fails, the process exits, exactly as it does when
  the OIDC discovery fetch fails.
- **A refresh failure keeps the last good table** and logs a `grants_fetch` warning.
- **A stale table refuses.** When the last successful fetch is older than 3 refresh intervals (at
  least 3 minutes; 15 minutes with the default 300 s), every call gets
  `503 {"code":"upstream_error","error":"grants unavailable"}` and the gateway logs `grants_stale`.
  So a revoked grant stops working even while refreshes fail.

### What the service account may and may not do

| The Jira service account | Why |
|---|---|
| **Must** be able to browse every granted project | The read client harvests properties only from projects it can browse, and pre-flights and reads go through it |
| **Must** have the Jira permissions each write route needs on projects granted `write` (comment, transition, edit labels, create, link, set issue properties) | The write client makes those calls |
| **Must not** be in projects that no repository should reach | One account covers the union of all grants. Comment bodies and other free text pass through, so its project access is the backstop |
| **Should not** have **Administer Projects** or site admin | The gateway never sets a project property, so admin rights only widen what a leaked gateway credential could do |

Use separate read and write OAuth clients. To make a project ungrantable, remove the service
account from it.

## Static grants (the config file)

Use static grants for local tests or when you do not want project admins to grant access. The
`grants` array and `grants_property_key` are mutually exclusive.

1. Write the grants file. Each entry carries a `cloudId` and a list of projects at one level.
   Several entries for one repository merge per project and level, so you can write
   read-`ABC`, write-`XYZ` by hand:

   ```json
   [
     {"repository": "example-org/example-repo", "repository_id": "123456789", "repository_owner_id": "987654321",
      "cloudId": "00000000-0000-0000-0000-000000000000", "level": "read", "projects": ["ABC"]},
     {"repository": "example-org/example-repo", "repository_id": "123456789", "repository_owner_id": "987654321",
      "cloudId": "00000000-0000-0000-0000-000000000000", "level": "write", "projects": ["XYZ"]}
   ]
   ```

   The gateway refuses entries that disagree about a repository's ids or cloud id, two
   repositories that share a `repository_id`, and a project granted at two levels.

2. For a Cloud Run deploy, save it as `deploy/grants.json` (git-ignored), set both
   `GRANTS_PROPERTY_KEY=` and `CLOUD_ID=` empty in `deploy/gateway.local.env` (or the
   environment's `--local` file), then render and
   check it. Run here, with a copy of `deploy/grants.example.json` saved as `deploy/grants.json`:

   ```console
   $ python3 deploy/render.py --grants deploy/grants.json
   gateway.local.env overrides CLOUD_ID
   gateway.local.env overrides GRANTS_PROPERTY_KEY
   wrote .../deploy/out/config.json
   $ ./jira-gateway -check -config deploy/out/config.json
   config ok: 3 static grant(s), audience fullsend-jira-gateway, issuer https://token.actions.githubusercontent.com
   ```

   The example file has four entries for three repositories, so the check reports 3 grants. With
   the two-entry file above, it reports 1.

3. Optionally check every grant's ids against GitHub with
   `python3 deploy/render.py --grants deploy/grants.json --verify-ids` (needs `gh`; not run here:
   the example repositories do not exist). It prints `all grant ids match GitHub`, or one
   `MISMATCH` line per wrong grant and exits 1. Dynamic grants do not need it: wrong ids match no
   token.

A static grant changes only with a new deploy of the config secret.

## Check that it worked

1. **The gateway saw the grant.** In dynamic mode, find the next `grants_fetch` log line after
   your change. `grants` counts repository identities and `skipped` counts malformed grant
   entries:

   ```json
   {"severity":"INFO","message":"grants_fetch","time":"...","instance":"a60f03cdbb6e6427","trigger":"refresh","outcome":"ok","projects":12,"grants":3,"skipped":0}
   ```

   This line is an example: not run here, it needs a live Jira site.

2. **A call goes through.** Run this job in the granted repository. It requests an OIDC token for
   the gateway's audience, then calls `GET /myself` through the gateway. The job needs
   `permissions: id-token: write`, or GitHub does not set the two `ACTIONS_ID_TOKEN_REQUEST_*`
   variables. It uses `curl` and `jq`, which GitHub's `ubuntu-latest` runners include. Set all
   three `env` values: `GATEWAY_URL` to your gateway's base URL, `AUDIENCE` to the gateway's
   `audience` and `CLOUD_ID` to your site's cloud id:

   ```yaml
   jobs:
     jira-check:
       runs-on: ubuntu-latest
       permissions:
         id-token: write
       steps:
         - name: Call Jira through the gateway
           env:
             GATEWAY_URL: https://jira-gateway.example.com
             AUDIENCE: fullsend-jira-gateway
             CLOUD_ID: 00000000-0000-0000-0000-000000000000
           run: |
             TOKEN=$(curl -s -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
               "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$AUDIENCE" | jq -r .value)
             echo "::add-mask::$TOKEN"
             curl -s -w '\nHTTP %{http_code}\n' -H "Authorization: Bearer $TOKEN" \
               "$GATEWAY_URL/ex/jira/$CLOUD_ID/rest/api/3/myself"
   ```

   `ACTIONS_ID_TOKEN_REQUEST_TOKEN` is not the OIDC token: it is the bearer the job uses to ask
   GitHub for one. The answer is JSON, and its `value` field is the OIDC token. Success is
   `HTTP 200` after the Jira service account's user details: the token and the grant match. Not
   run here: it needs a GitHub Actions job and a deployed gateway. With an `on:` trigger
   added, the workflow passes `actionlint` (run here).

## How a grant is matched

- The caller's token must match all three of `repository` (ignoring case), `repository_id` and
  `repository_owner_id`. A grant with wrong ids matches no token: it is a dead grant, never a
  wider one.
- The level is **per project**. A repository may read one project and write another.
- Every allowed call is checked against the level of the project it touches: the project an issue
  key resolves to (the [pre-flight](api.md#pre-flight) decides), the project a create names in its
  body, or the projects a JQL query names. The write level includes the read one.
- fullsend's poller needs the write level on every project in the repository's allowed targets: it
  writes its lock and checkpoint issue properties.

## Troubleshooting

| Error code or event | Cause | Fix |
|---|---|---|
| `"code":"not_granted"` on every call | No grant matches the token's repository and both ids, or the path's cloud id differs | Check the property's entry for the repository: its key, its `repository_id` and its `repository_owner_id`. Check that the cloud id in the request path is the gateway's `cloud_id`. Look for a `grants_skip` event |
| `"code":"not_granted"` on one issue | The issue moved out of a granted project, or a write call on a project granted `read` | Check the issue's current key and the project's level. The request log line's `reason` says which |
| `"code":"unauthenticated"` from the check job | The token was requested for another audience, or `TOKEN` is empty because the job lacks `id-token: write` | Set `AUDIENCE` to the gateway's `audience` and add the permission |
| `grants_skip` with `the property is not a grant map` | The value is not a strict JSON map: not an object, duplicate keys (also keys that differ only in case), invalid UTF-8, or nesting deeper than 64 levels | Fix the value, then wait one refresh |
| `grants_skip` with `a grant entry is not a level, repository_id and repository_owner_id object` | An entry is not an object, or does not hold exactly three keys. A property written as one object with `repository`, `repository_id`, `repository_owner_id` and `level` at the top level logs this four times, once per key | Fix the entry. Write the property as a map keyed by repository, as in step 1 |
| `grants_skip` with `a grant entry's repository, ids or level are invalid` | An entry's key is not `owner/name`, one of its three keys has another name, or an id or the level has the wrong shape (ids with a leading zero, a level other than read or write) | Fix the entry |
| `grants_skip` with `the property value is too large` | Over 32,768 bytes | Shorten it |
| `grants_skip` with `the project is listed twice at different levels` | One fetch saw the same project twice, with two levels for the same repository. This can happen when the property changes while the gateway reads the project list | Nothing to fix if it is gone at the next refresh |
| `grants_skip` with `N more malformed grant entries, not listed` | The property has more than five malformed entries | Read the property and fix every entry |
| `grants_fetch` with `"emptied":true`, then `not_granted` everywhere | A fetch succeeded but found no grant | Check that the service account is in every granted project and that the properties use the gateway's property key |
| `503` with `"error":"grants unavailable"`, `grants_stale` event | Refreshes failed for 3 intervals | Fix what the `grants_fetch` warnings say. Calls work again after the next successful fetch |
| Startup exits with `grants fetch from cloud ...` | The first fetch failed | Check the read client's secret mounts and the site. The gateway does not start without a table |
| `config: grants_refresh_seconds is only used with grants_property_key` | A refresh interval in a static config | Remove it |

More log fields and outcomes are in [operations](operations.md#logs-and-audit-events).
