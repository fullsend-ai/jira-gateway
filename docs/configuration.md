# Configuration reference

This page lists every setting the gateway reads, with its default, its allowed range and what it
does. Use it when you write a config by hand or change `deploy/gateway.env`. To check a config
file, run `jira-gateway -check -config FILE`: it validates the file without reading any secret or
touching the network.

New to a term such as audience, grant or cloud id? See [Terms](../README.md#terms).

- [Command-line flags and environment](#command-line-flags-and-environment)
- [Gateway config file](#gateway-config-file)
- [Deploy settings: deploy/gateway.env](#deploy-settings-deploygatewayenv)
- [Your own values: local files, --local and --project](#your-own-values-local-files---local-and---project)
- [Try a static config locally](#try-a-static-config-locally)

## Command-line flags and environment

| Name | Default | Meaning |
|---|---|---|
| `-config FILE` | `/etc/jira-gateway/config/config.json` | The config file: settings and, for static grants, the grant table |
| `-check` | off | Validate the config file, print a one-line summary and exit. Reads no secret, makes no network call |
| `PORT` (environment) | unset | Used only when `listen` is empty: the gateway listens on `:$PORT` |
| `GOMEMLIMIT` (environment) | unset | The Go runtime's soft memory limit. The deploy script sets it to 80% of the instance memory; see [operations](operations.md#memory-budget) |

## Gateway config file

One JSON object holds the settings and, in static mode, the grant table. The gateway refuses
unknown fields, duplicate keys and trailing data. A setting that is `0` or unset takes its default
unless the table says otherwise.

| Field | Default | Allowed | Meaning |
|---|---|---|---|
| `listen` | `:$PORT`, else `:8080` | any listen address | Address the HTTP server binds to |
| `issuer` | `https://token.actions.githubusercontent.com` | https URL | The token's `iss` must equal it exactly. The signing keys come from its OIDC discovery document, fetched at startup |
| `audience` | none: required | non-empty string | The token's `aud` must contain it |
| `clock_skew_seconds` | 30 | 1 to 120 (0 means the default) | Allowed clock skew on the token's `exp` and `nbf` |
| `upstream_base_url` | `https://api.atlassian.com` | https URL | Where allowed calls go |
| `token_url` | `https://auth.atlassian.com/oauth/token` | https URL | OAuth `client_credentials` endpoint; the request body is JSON |
| `read_client_id_file`, `read_client_secret_file` | none: required | file paths | Files holding the read OAuth client. It serves every read route, read pre-flights and the dynamic grant fetch |
| `write_client_id_file`, `write_client_secret_file` | none | file paths | Files holding the write OAuth client, used by write routes and their pre-flights. Required when a static grant has a writable project, and always with `grants_property_key`, because a project property can grant write at any time |
| `max_request_bytes` | 1 MiB (1048576) | positive bytes | Larger request bodies get `413` |
| `max_response_bytes` | 3 MiB (3145728) | positive bytes | Larger upstream bodies get `502`; see the [memory budget](operations.md#memory-budget) |
| `preflight_cache_seconds` | 60 | 0 to 300; 0 disables the cache | How long read routes reuse a confirmed issue lookup; see [pre-flight cache](operations.md#pre-flight-cache) |
| `filter_slots` | 2 | 1 to 16 | How many responses are filtered at once. A caller waits up to 5 s for a slot, then gets `503` |
| `cloud_id` | none | `[A-Za-z0-9-]`, 1 to 64 characters | The Jira site the dynamic grant fetch walks. Required with `grants_property_key`, refused without it |
| `grants_property_key` | unset | `[A-Za-z0-9._-]`, 1 to 255 characters | When set, grants come from this Jira project property (dynamic mode). A static `grants` array is then refused. The deploy default is `fullsend.grants` |
| `grants_refresh_seconds` | 300 | 60 to 3600 | How often the dynamic table is fetched again. It is the only way a grant change reaches the gateway. Refused without `grants_property_key`; 0 is refused |
| `grants` | none | array of grant entries | The static grant table. Required without `grants_property_key`. See [grants](grants.md#static-grants-the-config-file) |

URL settings must use `https`. Plain `http` is accepted only on a loopback host (`127.0.0.1`,
`localhost`, `::1`), for tests. A URL with credentials, a query or a fragment is refused.

The OAuth client id and secret come only from files, never from flags, the environment or the
config itself. On Cloud Run the files are Secret Manager mounts. The gateway reads them on every
token fetch, so it picks up a rotated mount, and it never logs them. At startup it checks that the
files can be read.

### Grant entry fields (static mode)

Mind the spelling: the top-level setting is `cloud_id` (dynamic mode only), but inside a static
grant entry the field is `cloudId`, as in Jira's API paths.

| Field | Rule |
|---|---|
| `repository` | `owner/name`; must equal the token's `repository` claim, ignoring case |
| `repository_id`, `repository_owner_id` | Positive digit strings without a leading zero, at most 20 digits; must equal the token's claims |
| `cloudId` | The Jira site's cloud id; must equal the `{cloudId}` in the request path |
| `level` | `read` or `write`, applied to each of the entry's projects |
| `projects` | At least one project key matching `^[A-Z][A-Z0-9_]+$`, compared case-sensitively |

## Deploy settings: deploy/gateway.env

`deploy/render.py` reads this file and writes the gateway config; `deploy/deploy.sh` reads it for
the Cloud Run flags. Each line is plain `KEY=VALUE`: no quotes, no inline comments, no duplicates.
Values may hold only `A-Z a-z 0-9 . _ : / -`, because `deploy.sh` evaluates them as shell
assignments.

| Key | Default in the file | Allowed | Meaning |
|---|---|---|---|
| `P` | `example-project` (placeholder) | a GCP project id: 6 to 30 lower-case letters, digits and hyphens, starting with a letter, not ending with a hyphen | The GCP project. `deploy.sh --execute` refuses the placeholder. `--project` or a local file overrides it |
| `R` | `us-central1` | a region | The Cloud Run and Artifact Registry region |
| `N` | `fullsend-jira-gateway` | 6 to 30 lower-case letters, digits and hyphens, starting with a letter, not ending with a hyphen | Name of the Cloud Run service, the Artifact Registry repository, the runtime service account and the `purpose=` label. The 30-character limit is the service account id's |
| `AUD` | empty: same as `N` | empty, or a plain value | Written to `audience`: the audience callers request their token for. An explicit value can be set here only, never in a local file |
| `ISSUER` | `https://token.actions.githubusercontent.com` | https URL | Written to `issuer` |
| `CONFIG_SECRET` | empty: `$N-grants` | empty, or a Secret Manager name | Holds the rendered config. `deploy.sh secrets` writes it |
| `READ_ID_SECRET`, `READ_SECRET_SECRET` | empty: `$N-read-client-id`, `$N-read-client-secret` | empty, or Secret Manager names | The read OAuth client. You create them; `deploy.sh` never reads the values |
| `WRITE_ID_SECRET`, `WRITE_SECRET_SECRET` | empty: `$N-write-client-id`, `$N-write-client-secret` | empty, or Secret Manager names | The write OAuth client. You create them |
| `MIN_INSTANCES` | 0 | 0 to `MAX_INSTANCES` | Cloud Run minimum instances. 0 scales to zero, so the first call after idle waits for a cold start (and, with dynamic grants, the first grant fetch). A production gateway usually wants 1 |
| `MAX_INSTANCES` | 1 | 1 or more | Cloud Run maximum instances. Each instance holds its own grant table and pre-flight cache, and the memory budget applies per instance |
| `CONCURRENCY` | 10 | 1 or more, within the memory budget | Cloud Run requests in flight per instance. Raising it raises each instance's memory need |
| `CPU` | 1 | whole number, 1 or more | Cloud Run CPUs per instance |
| `MEMORY` | `512Mi` | `<n>Mi` or `<n>Gi`, within the memory budget | Instance memory. `GOMEMLIMIT` is set to 80% of it (409 MiB for 512Mi) |
| `MAX_RESPONSE_BYTES` | 3145728 | 1 or more, within the memory budget | Written to `max_response_bytes` |
| `FILTER_SLOTS` | 2 | 1 to 16 | Written to `filter_slots` |
| `CLOUD_ID` | `00000000-0000-0000-0000-000000000000` (placeholder) | a cloud id, or empty | Written to `cloud_id`. With dynamic grants, `deploy.sh --execute` refuses the placeholder. Must be empty when `GRANTS_PROPERTY_KEY` is empty |
| `GRANTS_PROPERTY_KEY` | `fullsend.grants` | a property key, or empty | Written to `grants_property_key`. Empty (together with an empty `CLOUD_ID`) renders the static `--grants` file instead |
| `GRANTS_REFRESH_SECONDS` | 300 | 60 to 3600 | Written to `grants_refresh_seconds` in dynamic mode |

Empty `AUD` and secret names are derived from `N` after any override, so a local file that sets
`N` moves them too. `--print-env` prints the resolved values.

The memory budget rule is `12 x CONCURRENCY x MAX_RESPONSE_BYTES + 32 MiB <= GOMEMLIMIT`.
`render.py` refuses a combination that breaks it; see
[operations](operations.md#memory-budget).

The template `deploy/config.tmpl.json` fixes the rest: the OAuth client files are mounted under
`/etc/jira-gateway/` (`read-client-id/value`, `read-client-secret/value`, `write-client-id/value`,
`write-client-secret/value`). `max_request_bytes`, `clock_skew_seconds` and
`preflight_cache_seconds` are not in `gateway.env`, so a deploy uses their defaults.

## Your own values: local files, --local and --project

A git-ignored local file holds the values that differ per environment, one `KEY=VALUE` per line.
By default it is `deploy/gateway.local.env`, read if it exists. With `--local FILE` (on
`deploy.sh` or `render.py`) the named file is read instead, and it must exist. Any
`deploy/*.local.env` is git-ignored, so you can keep one file per environment; see
[More than one environment](deploy.md#more-than-one-environment).

A local file may set only `P`, `R`, `N`, `CLOUD_ID`, `GRANTS_PROPERTY_KEY`,
`GRANTS_REFRESH_SECONDS`, `MIN_INSTANCES` and `MAX_INSTANCES`. Any other key is an error that
names it: `ISSUER`, `AUD`, the secret names, `CONCURRENCY`, `CPU`, `MEMORY`, `MAX_RESPONSE_BYTES`
and `FILTER_SLOTS` stay in the reviewed `gateway.env`. `render.py` prints the name of each key it
overrides, never the value, on stderr.

`--project ID` (on `deploy.sh` or `render.py`) sets `P` from the command line. It goes through the
same project id check and is reported as `command line overrides P`. For `P` the order is: the
command line, then the local file, then `gateway.env`.

`GRANTS_PROPERTY_KEY` and `CLOUD_ID` in a local file pick the grant source. Clearing both switches
the deploy to the static grants file (`deploy/grants.json` by default, also git-ignored; pass
`--grants FILE` to use another). So a local file is part of the deployment's trust configuration:
review it like `gateway.env`.

## Try a static config locally

This runs the gateway on your machine with one static grant and fake client files. It needs
network access to GitHub, because the gateway fetches the issuer's OIDC discovery document and
keys at startup. It does not need a Jira account. `deploy/out/` is git-ignored.

1. Build the binary (see the [README quick start](../README.md#quick-start)) and write fake
   client files:

   ```console
   $ mkdir -p deploy/out
   $ printf 'any-text\n' > deploy/out/read-id
   $ printf 'any-text\n' > deploy/out/read-secret
   ```

2. Write `deploy/out/local.json` with this content:

   ```json
   {
     "listen": "127.0.0.1:8080",
     "audience": "fullsend-jira-gateway",
     "read_client_id_file": "deploy/out/read-id",
     "read_client_secret_file": "deploy/out/read-secret",
     "grants": [
       {"repository": "example-org/example-repo", "repository_id": "123456789", "repository_owner_id": "987654321",
        "cloudId": "00000000-0000-0000-0000-000000000000", "level": "read", "projects": ["ABC"]}
     ]
   }
   ```

3. Check it, then start the gateway:

   ```console
   $ ./jira-gateway -check -config deploy/out/local.json
   config ok: 1 static grant(s), audience fullsend-jira-gateway, issuer https://token.actions.githubusercontent.com
   $ ./jira-gateway -config deploy/out/local.json
   {"severity":"INFO","message":"started","time":"2026-12-02T15:23:46.576789Z","instance":"94237d1250cec452","detail":"listening on 127.0.0.1:8080, 1 grant(s)"}
   ```

4. In a second terminal, probe it:

   ```console
   $ curl -s http://127.0.0.1:8080/healthz
   {"status":"ok"}
   $ curl -s -H 'Authorization: Bearer not-a-jwt' http://127.0.0.1:8080/ex/jira/00000000-0000-0000-0000-000000000000/rest/api/3/myself
   {"code":"unauthenticated","error":"unauthorized"}
   ```

   The gateway logs one line per refused call:

   ```json
   {"severity":"WARNING","message":"request","time":"2026-12-02T15:23:46.815902Z","instance":"94237d1250cec452","method":"GET","path":"unmatched","decision":"deny","reason":"unauthenticated","code":"unauthenticated","preflight_calls":0,"status":401,"latency_ms":0}
   ```

A real call needs a GitHub Actions OIDC token for the configured audience, from a job with
`id-token: write`, and real OAuth clients. Not run here: it needs a GitHub Actions job and Jira
credentials.

| Error text | Cause | Fix |
|---|---|---|
| `config: audience is required` | `audience` is missing | Add it |
| `config: read_client_id_file and read_client_secret_file are required (every read route and the dynamic fetch use the read client)` | A client file setting is missing | Add both read file paths |
| `config: write_client_id_file and write_client_secret_file are required with a write grant or grants_property_key` | A write grant or dynamic mode without the write client | Add both write file paths |
| `config: grants: a static grants array and grants_property_key are mutually exclusive` | Both grant sources set | Keep one |
| `config: cloud_id is only used with grants_property_key` | `cloud_id` in a static config | Remove it |
| `config: grants_refresh_seconds is only used with grants_property_key` | A refresh interval in a static config | Remove it |
| `config: not a strict JSON object (duplicate keys, trailing data or bad syntax)` | The file is not one clean JSON object | Fix the JSON |

Each error text above was printed by `./jira-gateway -check -config FILE` on a config with that
mistake (run here). The command exits 1.
