# Deploy on Cloud Run

This page walks you through deploying the gateway to a Google Cloud Run service with
`deploy/deploy.sh`, in any GCP project: dev, stage or production. The script is a **dry run by
default**: it prints every `gcloud`, `podman` and `curl` command and runs none. Start with a dry
run of each step, read what it would do, then add `--execute`.

The shortest path names your project on the command line:

```console
$ deploy/deploy.sh --project <your-project-id> <step>
```

Each command below is marked: **run here** (run in this repository, output pasted) or **not run
here** (with the reason). No GCP resource has been created by this repository.

## What the script does

It follows a render, check, apply, post-check pattern, one step per call. Two settings name the
target:

- `P` is the GCP project id: the project every step works in. It is set in `deploy/gateway.env`
  (placeholder `example-project`), a local file, or with `--project` on the command line.
- `N` is the service name, set in `deploy/gateway.env` (default `fullsend-jira-gateway`). The
  Cloud Run service, image repository, service account and secrets are all named after it.

| Step | What it does |
|---|---|
| `check` | Renders `deploy/out/config.json` and runs `jira-gateway -check` on it. Local; always runs, even in a dry run. In dynamic mode it validates the settings without fetching anything |
| `inventory` | Read-only: describes the service, service account, secrets and image repository |
| `image` | Creates the Artifact Registry repository `N` (label `purpose=N`), builds the Containerfile for linux/amd64, pushes it and records the digest in `deploy/out/<P>/<N>/image-digest`, one file per target. Refuses a dirty working tree |
| `sa` | Creates the GCP runtime service account `N` if it is missing (description `purpose=N`; service accounts have no labels) |
| `secrets` | Runs `check`, adds the rendered config as a new `N-grants` version if it changed, and grants the service account `secretAccessor` on it and on the four client secrets |
| `deploy` | Refuses unless this target's image digest file exists and all five secrets have an ENABLED version. Deploys the image digest with each secret mounted as a file at a pinned version, `--no-invoker-iam-check` (the gateway does its own authentication), `MIN_INSTANCES`/`MAX_INSTANCES`, label `purpose=N`, and `GOMEMLIMIT` at 80% of `MEMORY`. With dynamic grants it passes `--no-cpu-throttling`, so the refresh timer has CPU between requests; with static grants it passes `--cpu-throttling`. Then sends all traffic to the latest revision |
| `post` | Checks `/healthz` (`.status == "ok"`), a no-token call and a non-JWT bearer (401 with `.code == "unauthenticated"`, read with `jq` rather than by comparing whole bodies), and that the newest revision is ready with 100% of traffic |

Usage: `deploy/deploy.sh [--execute] [--project ID] [--local FILE] [--grants FILE] <step>`. Run it
without a step to print the help.

## Prerequisites

New to a term such as OIDC token, grant, cloud id or pre-flight? See [Terms](../README.md#terms).

- Tools: `bash`, `python3`, `go` for `check`; `gcloud`, `podman`, `curl` and `jq` for the other
  steps.
- A GCP project. To find its id, run `gcloud projects list` and read the `PROJECT_ID` column (not
  run here: it needs a GCP account).
- Two Atlassian OAuth clients (read and write) for the gateway's Jira service account. Whoever
  owns that account creates them and gives you their four values: a client id and a client secret
  for each. You store them in Secret Manager, as the next section shows. The script never reads
  them.
- The Jira service account **added to every granted project**, by whoever owns the Jira site. The
  read client browses exactly the projects it is in, and those are the projects whose grant
  properties can be harvested. See [grants](grants.md#what-the-service-account-may-and-may-not-do).
- Your site's **cloud id**: the id Atlassian gives a Jira site, used in every API path. Ask your
  site for it (not run here: it needs a Jira site; use your own site's host):

  ```console
  $ curl -s https://example.atlassian.net/_edge/tenant_info
  ```

  The value of the `cloudId` field in the answer is your cloud id.
- For dynamic grants (the default), each granted project's property set; see
  [grants](grants.md#dynamic-grants-a-jira-project-property). With the default
  `GRANTS_PROPERTY_KEY`, the static grants file is not read at all.

Settings live in `deploy/gateway.env`; your own values go in `deploy/gateway.local.env`, or one
local file per environment. Both are described in
[configuration](configuration.md#deploy-settings-deploygatewayenv).

### Store the four client values in Secret Manager

The `secrets` and `deploy` steps need these four secrets to exist, each with an enabled version.
Their names follow `N`. Create them once per environment, before step 6. Not run here: it needs a
GCP project and real client values.

1. Create each secret. Replace `example-project` with your project id, and
   `fullsend-jira-gateway` with your `N` if you changed it:

   ```console
   $ for s in read-client-id read-client-secret write-client-id write-client-secret; do
       gcloud secrets create "fullsend-jira-gateway-$s" --project example-project \
         --replication-policy=automatic --labels purpose=fullsend-jira-gateway
     done
   ```

2. Add each value as the secret's first version. `read -rs` reads the value without echoing it, so
   it never lands in your shell history. Paste the value, press Enter, then add it:

   ```console
   $ read -rs VALUE
   $ printf %s "$VALUE" | gcloud secrets versions add fullsend-jira-gateway-read-client-id --project example-project --data-file=-
   $ unset VALUE
   ```

   Repeat for `fullsend-jira-gateway-read-client-secret`,
   `fullsend-jira-gateway-write-client-id` and `fullsend-jira-gateway-write-client-secret`.

To check, run `gcloud secrets versions list <name> --project example-project` for each secret:
success is one version in state `enabled` (not run here: it needs a GCP project).

## Before you run with --execute

Before the first command of every step, the script prints the target and what to check, on
stderr. It never prompts: read the block, then decide. This is the block for the `deploy` step
(run here, dry run):

```console
$ deploy/deploy.sh --project my-team-project deploy
command line overrides P
# dry run: commands are printed, not run (add --execute to run them)
# target: service fullsend-jira-gateway in project my-team-project, region us-central1
#         audience fullsend-jira-gateway, grants dynamic: property fullsend.grants on cloud 00000000-0000-0000-0000-000000000000
# before you add --execute, check:
#   - my-team-project is the project you mean. This step deploys service fullsend-jira-gateway there; running instances are billed.
#   - The service is reachable from the internet. The gateway checks every caller's CI token itself; Cloud Run's own access check is off.
#   - It holds Jira credentials. Anyone who can deploy to my-team-project or read its secrets can use them.
#   - Any admin of a Jira project on this site can grant a repository access to that project.
#   - CPU stays allocated while an instance lives, which costs more than request-only billing.
#   - All traffic moves to the new revision at once. Rolling back (docs/deploy.md) moves traffic to an earlier revision only; it does not remove secret versions, IAM bindings or pushed images.
+ cat ./deploy/out/my-team-project/fullsend-jira-gateway/image-digest
...
```

What each line means:

- **Dry run is the default.** Without `--execute`, every command is printed and none runs, so you
  can read the whole step first.
- **What is created and billed.** `image` creates the Artifact Registry repository `N` and stores
  images in it. `sa` creates the service account `N`. `secrets` creates the secret `N-grants` and
  adds versions to it. It also binds `roles/secretmanager.secretAccessor` on all five secrets
  (`N-grants` and the four client secrets) to the runtime service account `N@P.iam.gserviceaccount.com`,
  with `gcloud secrets add-iam-policy-binding ... --condition=None`, on every run. `deploy` creates or updates the Cloud Run service `N`. Image storage, secret
  versions and running instances are billed to the project. `check`, `inventory` and `post`
  change nothing.
- **Public ingress, by design.** CI runners call the gateway from the internet, so the service
  takes traffic from anywhere and Cloud Run's invoker check is off. The gateway itself refuses any
  call without a valid CI token that a grant allows.
- **Who can reach the Jira credentials.** The four client secrets live in the project. Anyone who
  can read its secrets, or deploy a revision that runs as the service account, can use them.
  Keep both permissions to the people who run the gateway.
- **What a Jira project admin can do (dynamic grants).** The grant table is read from a Jira
  project property, so any admin of a granted project can give a repository access to that
  project. See [grants](grants.md#dynamic-grants-a-jira-project-property).
- **Always-allocated CPU (dynamic grants).** The refresh timer runs between requests, so the
  script deploys with `--no-cpu-throttling`. An instance is then billed for as long as it lives,
  not only while it serves a request.
- **Traffic switch.** `deploy` sends all traffic to the new revision at once. If it misbehaves,
  [roll back](#roll-back).
- **What a rollback does not undo.** Rolling back only moves traffic to an earlier revision. New
  Secret Manager versions stay enabled, the `secretAccessor` IAM bindings stay, pushed images stay
  in Artifact Registry, and Jira grant properties are untouched. See [Roll back](#roll-back) to
  disable a config version too.

## Steps

The dry runs below use `--project my-team-project` and the placeholder `CLOUD_ID`. Yours show your
own values. `...` replaces your clone's path, and long lines are cut.

1. **Set your values.** The `P` and `CLOUD_ID` in `gateway.env` are placeholders. If you skip this
   step, every `--execute` refuses before it runs anything (run here):

   ```console
   $ deploy/deploy.sh --execute check
   P is the placeholder example-project; pass --project <your-project-id> or set P=<your-project-id> in gateway.local.env to deploy
   ```

   Create `deploy/gateway.local.env` (git-ignored) with your project id and, for dynamic grants,
   your cloud id, found as in [Prerequisites](#prerequisites):

   ```text
   P=<your-project-id>
   CLOUD_ID=<your-site-cloud-id>
   ```

   The alternative for `P` is `--project <your-project-id>` on every call; it overrides the file.
   The examples below use `--project` and no local file.

   Without it, `--execute` still refuses the placeholder cloud id (run here):

   ```console
   $ deploy/deploy.sh --execute --project my-team-project check
   command line overrides P
   CLOUD_ID is the placeholder 00000000-0000-0000-0000-000000000000; set CLOUD_ID=<your-site-cloud-id> in gateway.local.env to deploy
   ```

   For static grants instead, leave `CLOUD_ID` and `GRANTS_PROPERTY_KEY` empty, so the whole
   `deploy/gateway.local.env` is (drop the `P` line if you pass `--project`):

   ```text
   P=<your-project-id>
   CLOUD_ID=
   GRANTS_PROPERTY_KEY=
   ```

   Then write `deploy/grants.json`; see [static grants](grants.md#static-grants-the-config-file).

2. **Check the config.** This step is local, so it runs even in a dry run (run here):

   ```console
   $ deploy/deploy.sh --project my-team-project check
   command line overrides P
   # dry run: commands are printed, not run (add --execute to run them)
   # target: service fullsend-jira-gateway in project my-team-project, region us-central1
   #         audience fullsend-jira-gateway, grants dynamic: property fullsend.grants on cloud 00000000-0000-0000-0000-000000000000
   # before you add --execute, check:
   #   - This step changes nothing in GCP: it renders and checks deploy/out/config.json.
   command line overrides P
   wrote .../deploy/out/config.json
   config ok: dynamic grants from property fullsend.grants on cloud 00000000-0000-0000-0000-000000000000 (refresh 300s), audience fullsend-jira-gateway, issuer https://token.actions.githubusercontent.com
   ```

   Success is the `config ok:` line with your cloud id. The script reads the settings more than
   once, so an override line can appear twice.

3. **Look at what exists.** Dry run, run here (the warning block is cut from here on):

   ```console
   $ deploy/deploy.sh --project my-team-project inventory
   ...
   + gcloud run services describe fullsend-jira-gateway --project my-team-project --region us-central1 --format=value\(status.url\,status.latestReadyRevisionName\)
   + gcloud iam service-accounts describe fullsend-jira-gateway@my-team-project.iam.gserviceaccount.com --project my-team-project --format=value\(email\)
   ...
   ```

   Then `deploy/deploy.sh --execute --project <your-project-id> inventory`. Not run here: it needs
   a GCP project.

4. **Build and push the image.** Dry run, run here (on a clean tree; the tag is the commit):

   ```console
   $ deploy/deploy.sh --project my-team-project image
   ...
   + gcloud artifacts repositories create fullsend-jira-gateway --project my-team-project --location us-central1 --repository-format docker --labels purpose=fullsend-jira-gateway
   + podman build --platform linux/amd64 -f ./Containerfile -t us-central1-docker.pkg.dev/my-team-project/fullsend-jira-gateway/jira-gateway:27fd24eee180 .
   + podman push --authfile ... --digestfile ./deploy/out/my-team-project/fullsend-jira-gateway/image-digest us-central1-docker.pkg.dev/my-team-project/fullsend-jira-gateway/jira-gateway:27fd24eee180
   ```

   Then add `--execute`. Not run here: it needs a GCP project. With `--execute` it prints
   `image <repository>@<digest> (<tag>)`. The digest goes to `deploy/out/<P>/<N>/image-digest`,
   so each project and service name keeps its own; `deploy` reads the file for the same target.

5. **Create the GCP service account.** The gateway runs as this account; it is not the Jira
   service account. Dry run, run here:

   ```console
   $ deploy/deploy.sh --project my-team-project sa
   ...
   + gcloud iam service-accounts create fullsend-jira-gateway --project my-team-project --display-name Jira\ gateway\ \(fullsend-jira-gateway\) --description purpose=fullsend-jira-gateway
   ```

   Then add `--execute`. Not run here: it needs a GCP project.

6. **Store the config and grant secret access.** The four client secrets must exist first; see
   [Store the four client values](#store-the-four-client-values-in-secret-manager). Dry run, run
   here:

   ```console
   $ deploy/deploy.sh --project my-team-project secrets
   ...
   wrote .../deploy/out/config.json
   config ok: dynamic grants from property fullsend.grants on cloud 00000000-0000-0000-0000-000000000000 (refresh 300s), audience fullsend-jira-gateway, issuer https://token.actions.githubusercontent.com
   + gcloud secrets create fullsend-jira-gateway-grants --project my-team-project --replication-policy automatic --labels purpose=fullsend-jira-gateway
   ...
   + gcloud secrets versions add fullsend-jira-gateway-grants --project my-team-project --data-file=./deploy/out/config.json
   + gcloud secrets add-iam-policy-binding fullsend-jira-gateway-grants --project my-team-project --member serviceAccount:fullsend-jira-gateway@my-team-project.iam.gserviceaccount.com --role roles/secretmanager.secretAccessor --condition=None
   ...
   ```

   Then add `--execute`. Not run here: it needs a GCP project. With `--execute`, an unchanged
   config prints `config unchanged: version <n>` and adds no version.

7. **Deploy.** Read [Before you run with --execute](#before-you-run-with---execute) first. Dry
   run, run here:

   ```console
   $ deploy/deploy.sh --project my-team-project deploy
   ...
   + cat ./deploy/out/my-team-project/fullsend-jira-gateway/image-digest
   + gcloud secrets versions list fullsend-jira-gateway-grants --project my-team-project --filter=state=ENABLED --sort-by=~createTime --limit 1 --format=value\(name.basename\(\)\)
   ...
   + gcloud run deploy fullsend-jira-gateway --project my-team-project --region us-central1 --image us-central1-docker.pkg.dev/my-team-project/fullsend-jira-gateway/jira-gateway@sha256:\<digest-from-image-step\> --service-account fullsend-jira-gateway@my-team-project.iam.gserviceaccount.com --no-invoker-iam-check --ingress all --port 8080 --max-instances 1 --min-instances 0 --concurrency 10 --cpu 1 --memory 512Mi --no-cpu-throttling --labels purpose=fullsend-jira-gateway --set-env-vars GOMEMLIMIT=409MiB --set-secrets /etc/jira-gateway/config/config.json=fullsend-jira-gateway-grants:\<fullsend-jira-gateway-grants-version\>\,...
   + gcloud run services update-traffic fullsend-jira-gateway --project my-team-project --region us-central1 --to-latest
   ```

   The `<...>` values are the script's dry-run placeholders. Then add `--execute`. Not run here:
   it needs a GCP project and the four client secrets.

8. **Check the live service.** Dry run, run here:

   ```console
   $ deploy/deploy.sh --project my-team-project post
   ...
   + gcloud run services describe fullsend-jira-gateway --project my-team-project --region us-central1 --format=value\(status.url\)
   + curl https://\<service-url\>/healthz
   + curl https://\<service-url\>/ex/jira/x/rest/api/3/myself
   + curl -H authorization:\ Bearer\ not-a-jwt https://\<service-url\>/ex/jira/x/rest/api/3/myself
   + gcloud run services describe fullsend-jira-gateway --project my-team-project --region us-central1 --format=json
   ```

   Then add `--execute`. Not run here: it needs a deployed service.

## What success looks like

- `deploy/deploy.sh --execute post` exits 0. It prints one `ok   <check>: <status> <body>` line for
  each of `health`, `no token` and `non-JWT bearer`, then `ok   revision <name> ready, 100% traffic`.
- The service log has a `started` line, and in dynamic mode a `grants_fetch` line with
  `"trigger":"startup","outcome":"ok"`. See [operations](operations.md#logs-and-audit-events).
- A CI job of a granted repository gets `200` from `GET /ex/jira/{cloudId}/rest/api/3/myself`
  through the gateway.

None of these was run here: they need a deployed service.

## Roll back

Each `deploy` creates a new Cloud Run revision that pins its image digest and the secret versions
it mounts. To roll back, send all traffic to the previous revision (not run here: it needs a
deployed service):

```console
$ gcloud run revisions list --service fullsend-jira-gateway --project example-project --region us-central1
$ gcloud run services update-traffic fullsend-jira-gateway --project example-project --region us-central1 --to-revisions <previous-revision>=100
```

`<previous-revision>` is a name from the `REVISION` column of the first command. Revision names
end in a sequence number and a suffix (for example `fullsend-jira-gateway-00004-abc`): take the
one numbered just below the revision you want to leave.

The old revision comes back with its own image and config version. A rollback moves traffic
only. It does not undo anything else:

| Stays after a rollback | Why it matters |
|---|---|
| New Secret Manager versions stay enabled | The next `deploy` mounts the newest enabled version again, including a bad config |
| The `secretAccessor` IAM bindings stay | The service account can still read all five secrets |
| Pushed images stay in Artifact Registry | They are still stored and billed |
| Jira grant properties are untouched | Dynamic grants live in Jira: revoke a grant by removing its project property |

If the config must be reverted too, disable the bad config version, so `deploy` no longer picks it
(not run here: it needs a GCP project; `<bad-version>` is from
`gcloud secrets versions list fullsend-jira-gateway-grants --project example-project`):

```console
$ gcloud secrets versions disable <bad-version> --secret fullsend-jira-gateway-grants --project example-project
```

Running `secrets` again with the old config instead adds it back as the newest version.

## More than one environment

Run one gateway per environment, each from its own local file. The steps are the ones above, with
`--local` added.

1. Write one git-ignored file per environment in `deploy/`. Any name ending in `.local.env` is
   ignored. For example `deploy/dev.local.env`:

   ```text
   P=my-team-dev-gw
   N=jira-gw-dev
   CLOUD_ID=<dev-site-cloud-id>
   ```

   and `deploy/prod.local.env`:

   ```text
   P=my-team-prod-gw
   N=jira-gw-prod
   CLOUD_ID=<prod-site-cloud-id>
   MIN_INSTANCES=1
   ```

   A local file may set only `P`, `R`, `N`, `CLOUD_ID`, `GRANTS_PROPERTY_KEY`,
   `GRANTS_REFRESH_SECONDS`, `MIN_INSTANCES` and `MAX_INSTANCES`.
2. Store the four client secrets for each environment under its own names, as in
   [Store the four client values](#store-the-four-client-values-in-secret-manager). They must
   exist before you run that environment's `secrets` step (step 6 of [Steps](#steps)): `secrets`
   grants the service account access to them, and `deploy` refuses without an enabled version
   of each.
3. Run every step with that environment's file, in the order of [Steps](#steps), for example
   `deploy/deploy.sh --local deploy/prod.local.env sa`. Check the target line each time. Run here,
   with an example cloud id:

   ```console
   $ deploy/deploy.sh --local deploy/prod.local.env sa
   prod.local.env overrides CLOUD_ID
   prod.local.env overrides MIN_INSTANCES
   prod.local.env overrides N
   prod.local.env overrides P
   # dry run: commands are printed, not run (add --execute to run them)
   # target: service jira-gw-prod in project my-team-prod-gw, region us-central1
   #         audience jira-gw-prod, grants dynamic: property fullsend.grants on cloud 11111111-2222-3333-4444-555555555555
   # before you add --execute, check:
   #   - my-team-prod-gw is the project you mean. This step creates the service account jira-gw-prod@my-team-prod-gw.iam.gserviceaccount.com if it is missing.
   + gcloud iam service-accounts create jira-gw-prod --project my-team-prod-gw --display-name Jira\ gateway\ \(jira-gw-prod\) --description purpose=jira-gw-prod
   ```

   Run `image` for each environment whose project or service name differs. Registries are per
   project, and the digest is recorded per target, so `deploy` never reuses another
   environment's image. The prod dry run writes its own digest file (run here, `push` line only):

   ```console
   $ deploy/deploy.sh --local deploy/prod.local.env image
   ...
   + podman push --authfile ... --digestfile ./deploy/out/my-team-prod-gw/jira-gw-prod/image-digest us-central1-docker.pkg.dev/my-team-prod-gw/jira-gw-prod/jira-gateway:27fd24eee180
   ```

   Without it, `deploy` refuses before any GCP call (run here, warning block cut):

   ```console
   $ deploy/deploy.sh --execute --local deploy/prod.local.env deploy
   ...
   deploy: no image digest at ./deploy/out/my-team-prod-gw/jira-gw-prod/image-digest; run the image step for this target first: deploy/deploy.sh --execute --local deploy/prod.local.env image
   ```

These names follow `N`, so each environment gets its own:

| What | Name |
|---|---|
| Cloud Run service, image repository, service account | `N` (`N@P.iam.gserviceaccount.com`) |
| Config secret | `N-grants` |
| Client secrets | `N-read-client-id`, `N-read-client-secret`, `N-write-client-id`, `N-write-client-secret` |
| Default audience | `N` |

What must differ per environment:

- **The GCP project or the service name.** Two environments in one project need two values of `N`.
- **The Jira side.** Use a separate Jira site (and cloud id), or at least separate Jira service
  accounts and OAuth clients, so a dev credential cannot reach production projects.
- **The audience.** It follows `N` unless `AUD` is set in `gateway.env`, so distinct names give
  distinct audiences. A token minted for one gateway is then refused by the other.

Each repository's fullsend config must name its environment's gateway: `api_url` is that
service's URL and `audience` is its audience. See
[Using it with fullsend](design.md#using-it-with-fullsend).

## Production checklist

- [ ] `MIN_INSTANCES=1` in the environment's local file, so the first call after idle does not
      wait for a cold start and a first grant fetch.
- [ ] `MAX_INSTANCES` and `CONCURRENCY` sized for your load. Each instance holds its own grant
      table and pre-flight cache, and the [memory budget](operations.md#memory-budget) applies
      per instance.
- [ ] The four client secrets created for this environment, with this environment's values.
- [ ] The Jira service accounts hold no Administer Projects permission. See
      [grants](grants.md#what-the-service-account-may-and-may-not-do).
- [ ] The target block read before each `--execute`: project, service, audience and grants
      source.
- [ ] You know where to report a vulnerability and whom to contact: see
      [SECURITY.md](../SECURITY.md).

## Troubleshooting

| Error text | Cause | Fix |
|---|---|---|
| `P is the placeholder example-project; pass --project <your-project-id> or set P=<your-project-id> in gateway.local.env to deploy` | `--execute` with the placeholder project | Pass `--project`, or set `P` in the local file |
| `CLOUD_ID is the placeholder 00000000-0000-0000-0000-000000000000; set CLOUD_ID=<your-site-cloud-id> in gateway.local.env to deploy` | `--execute` in dynamic mode with the placeholder cloud id | Set `CLOUD_ID` in the local file |
| `P must be a GCP project id: 6 to 30 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen` | The project id is malformed | Copy it from the `PROJECT_ID` column of `gcloud projects list` |
| `N must be 6 to 30 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen (it is also the service account id)` | The service name does not fit a service account id | Choose a shorter or lower-case name |
| `bad.local.env:1: AUD may not be set here; only P, R, N, CLOUD_ID, GRANTS_PROPERTY_KEY, GRANTS_REFRESH_SECONDS, MIN_INSTANCES, MAX_INSTANCES may` | A key the local file may not override (here in a file named `bad.local.env`) | Change it in `gateway.env` instead, through review |
| `--local deploy/missing.local.env: no such file` | The file named with `--local` does not exist | Check the path; it is relative to where you run the script |
| `gateway.env: CLOUD_ID is only used with GRANTS_PROPERTY_KEY` | `GRANTS_PROPERTY_KEY` cleared but `CLOUD_ID` kept | Clear both for static grants |
| `gateway.env: 12 x CONCURRENCY x MAX_RESPONSE_BYTES + 32 MiB = 752 MiB exceeds GOMEMLIMIT 409 MiB (80% of MEMORY 512Mi); lower CONCURRENCY or MAX_RESPONSE_BYTES, or raise MEMORY` | The settings break the [memory budget](operations.md#memory-budget) (this text is for `CONCURRENCY=20`) | Lower one of them, or raise `MEMORY` |
| `image: working tree is not clean` | Uncommitted changes; the image tag is the commit | Commit or stash, then rerun |
| `deploy: no image digest at .../deploy/out/<P>/<N>/image-digest; run the image step for this target first: deploy/deploy.sh --execute ... image` | `image` was not run for this project and service name; each target keeps its own digest | Run the `image` command the message names, then rerun `deploy` |
| `deploy: secret <name> has no ENABLED version; create it first (see docs/deploy.md)` | A client or config secret is missing | For a client secret, follow [Store the four client values](#store-the-four-client-values-in-secret-manager). For the config secret, run `secrets`. Then rerun `deploy` |
| `FAIL health: got ...` or `FAIL no token: got ...` | The service did not answer as expected | Read the service log; look for a startup exit |
| `FAIL revision created '...' ready '...' serving ...%` | The newest revision is not ready or not serving all traffic | Read the revision's log in Cloud Run; fix and redeploy, or [roll back](#roll-back) |
| Startup exits with `grants fetch from cloud ...` | The first dynamic grant fetch failed | See [grants troubleshooting](grants.md#troubleshooting) |
