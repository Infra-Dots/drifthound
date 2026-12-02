# drifthound

Detects cloud resources — AWS, Azure and Google Cloud — that aren't tracked by your Terraform code.

## Why

Most drift tools take a state file and report which **fields** of a resource changed since the last apply. drifthound answers a different question: **what's in your cloud account that no Terraform state file owns?**

It's built to handle the realistic case where infrastructure is split across many state files (per-environment, per-layer, per-team, Terragrunt module trees) and uses each state's scope — the accounts and regions it claims — to separate real drift from resources that simply aren't in scope for any state.

## Concepts

Every cloud resource lands in one of three buckets:

| Bucket | Meaning | Action |
| --- | --- | --- |
| `drift` | Exists in the provider, no state owns it, but some state's scope covers the (account, region) | Investigate — likely created out-of-band |
| `unscoped` | Exists in provider but **no** state file claims responsibility for that (account, region) | Add a state for this scope, or accept the gap |
| `ghost` | Listed in a state file but missing from the provider | Resource was deleted out-of-band; state needs refresh |

This three-bucket model is the main reason for drifthound's existence — graphing inventory tools don't make the scope-vs-drift distinction.

## Status

Alpha. End-to-end working: local-glob, S3, Terraform Cloud / Enterprise, and InfraDots state sources, Terraform state parsing (aws + azurerm + google providers), AWS Resource Explorer, Azure Resource Graph and GCP Cloud Asset Inventory cloud collectors, scope-aware diff. Terragrunt is not implemented yet.

## Install

From source:

```bash
go build -o drifthound ./cmd/drifthound
```

Requires Go 1.24 or newer.

Pre-built binaries are attached to each [GitHub release](../../releases) once a tag is published.

## Usage

Single state file:

```bash
./drifthound scan \
  --tfstate ./terraform.tfstate \
  --regions us-east-1,eu-west-1 \
  --use-explorer
```

Multiple state files via glob (note the quotes — let drifthound expand the glob, not the shell):

```bash
./drifthound scan \
  --tfstate "./envs/*/terraform.tfstate" \
  --regions us-east-1,eu-west-1 \
  --use-explorer
```

State files in S3 (one or more `s3://bucket/prefix` URIs; the prefix is walked recursively and every `.tfstate` / `.tfstate.json` / `.json` object is downloaded):

```bash
./drifthound scan \
  --tfstate-s3 s3://acme-tf-states/prod/ \
  --tfstate-s3 s3://acme-tf-states/staging/ \
  --regions us-east-1,eu-west-1 \
  --use-explorer
```

Terraform Cloud / Enterprise workspaces. By default every workspace in the org is included; use `--tfc-workspace` (exact name) and/or `--tfc-workspace-prefix` (matches everything starting with that string) to filter — the two are combined as a union:

```bash
export TFC_TOKEN=...   # or pass --tfc-token, or use TFE_TOKEN
./drifthound scan \
  --tfc-org acme \
  --tfc-workspace-prefix prod- \
  --tfc-workspace shared-services \
  --regions us-east-1,eu-west-1 \
  --use-explorer
```

For self-hosted Terraform Enterprise, add `--tfc-host tfe.acme.com`.

InfraDots workspaces use the same prefix / exact filter shape as TFC:

```bash
export IDP_TOKEN=...   # or pass --idp-token
./drifthound scan \
  --idp-org acme \
  --idp-workspace-prefix prod- \
  --idp-workspace shared-services \
  --regions us-east-1,eu-west-1 \
  --use-explorer
```

For self-hosted InfraDots, override `--idp-host <host>` (defaults to `app.infradots.com`). Workspaces without a current state version are logged and skipped rather than failing the scan.

### Azure

`--providers azure` enumerates via Azure Resource Graph (always enabled on a
subscription; the credentials only need the **Reader** role). Credentials come
from the environment: `AZURE_TENANT_ID`/`AZURE_CLIENT_ID`/`AZURE_CLIENT_SECRET`,
Terraform's `ARM_*` equivalents, or the SDK default chain (`az login`, managed
identity). Matching keys on the ARM resource ID, case-insensitively — the
Terraform `azurerm` state `id` is the same identifier Resource Graph returns.

```bash
export ARM_TENANT_ID=... ARM_CLIENT_ID=... ARM_CLIENT_SECRET=...
./drifthound scan \
  --tfstate "./envs/*/terraform.tfstate" \
  --providers azure \
  --accounts 00000000-0000-0000-0000-000000000000   # subscription IDs (optional)
```

`--providers aws,azure,gcp` scans several clouds in one run; `--use-explorer`
is shorthand for including `aws`. With `--accounts`, 36-char UUID entries go to
Azure as subscription filters, 12-digit entries stay AWS account IDs, and
everything else is a GCP project ID. Azure caveat: Resource Graph indexes
top-level (and some child) resource types, so state-only child resources such
as subnets can appear as false `ghost` entries — trust the `drift` bucket,
treat azure ghosts as best-effort.

### Google Cloud

`--providers gcp` enumerates via Cloud Asset Inventory `SearchAllResources`.
The Cloud Asset API must be enabled on the project
(`gcloud services enable cloudasset.googleapis.com` — a disabled API comes back
as an `inventory_api_disabled` error with Google's own activation URL) and the
credentials need `roles/cloudasset.viewer`. Credentials are Application Default
Credentials: `GOOGLE_APPLICATION_CREDENTIALS`, `gcloud auth application-default
login`, or the metadata server. Projects come from `--accounts`; with none, the
`GOOGLE_PROJECT` / `GOOGLE_CLOUD_PROJECT` env vars or the service account's own
project are used.

```bash
export GOOGLE_APPLICATION_CREDENTIALS=./sa.json
./drifthound scan \
  --tfstate "./envs/*/terraform.tfstate" \
  --providers gcp \
  --accounts my-project-id
```

Matching keys on the Cloud Asset path (`projects/p/zones/z/instances/i`), which
the terraform `google` provider usually uses as its `id`; legacy self-link URLs
are normalized and storage buckets are mapped to their asset path. State
resources whose id is not an asset path (IAM members, project services, …) are
counted `unverifiable` rather than reported as false ghosts.

JSON output for CI checks:

```bash
./drifthound scan --tfstate ./terraform.tfstate --use-explorer --json \
  | jq '.summary.drift'
```

The JSON is a versioned report envelope (`schema_version: "1"`):

```json
{
  "schema_version": "1",
  "scanned_at": "2026-12-01T02:00:00Z",
  "providers": ["aws"],
  "states": [{"name": "acme/networking", "accounts": ["123456789012"], "regions": ["eu-central-1"]}],
  "summary": {"drift": 17, "unscoped": 4, "ghost": 1, "unverifiable": 12, "states": 1, "cloud_resources": 1431},
  "drift": [{"provider": "aws", "arn": "arn:aws:s3:::orphan", "type": "AWS::S3::Bucket", "service": "s3", "region": "eu-central-1", "account": "123456789012", "origin": "cloud"}],
  "unscoped": [],
  "ghost": [],
  "errors": [{"source": "aws", "code": "no_aggregator_index", "message": "…", "remediation": "…"}]
}
```

Buckets are sorted by resource key, empty buckets are `[]`, never `null`.
`unverifiable` counts state resources without an `arn` attribute (e.g.
`aws_route_table_association`) — they can never match a Resource Explorer ARN,
so they are counted instead of being reported as false ghosts. Provider-side
problems (Resource Explorer not enabled, missing permissions) come back in
`errors[]` with a machine `code` and a `remediation`, and the exit code is
non-zero. The scan probes the provider *before* downloading any state, so a
disabled inventory API fails in seconds.

Run `./drifthound scan --help` for the full flag list.

## Serve mode

`drifthound serve --listen :8080` exposes scans over HTTP for platform use
(InfraDots runs it as a cluster-internal service). Auth is a shared bearer
token, required at startup via `DRIFTHOUND_API_TOKEN`.

- `POST /v1/scans` → `202 {"id": "..."}`. The body carries the scan options
  **plus per-request cloud credentials** and the InfraDots state source — the
  server holds no standing cloud or idp credentials, and request bodies are
  never logged:

  ```json
  {
    "check_only": false,
    "providers": ["aws", "azure"],
    "accounts": ["123456789012"],
    "regions": ["eu-central-1"],
    "idp": {"org": "acme", "token": "<short-lived token minted per scan>"},
    "credentials": {
      "aws_access_key_id": "...", "aws_secret_access_key": "...",
      "azure_tenant_id": "...", "azure_client_id": "...", "azure_client_secret": "...",
      "gcp_service_account_json": "{...}"
    }
  }
  ```

  `check_only: true` runs only the per-provider enablement probes and returns
  their coded errors in seconds — no state download.
- `GET /v1/scans/{id}` → `{"status": "running|done|error", "report": …,
  "error": …}`. Results are in-memory, kept for 1 h; scans run with bounded
  concurrency (2) and a 30 min timeout.
- `GET /healthz` — unauthenticated, for probes.

The Docker image (distroless, static binary) defaults to `serve`:

```bash
docker build -t drifthound .
docker run -p 8080:8080 -e DRIFTHOUND_API_TOKEN=... drifthound
```

## Filtering noisy services

`--exclude-service` drops resources by AWS service identifier from **both sides** of the diff — without this the excluded cloud resources would show up as "unscoped" and the excluded code resources as "ghost". The filter is pushed into the Resource Explorer query (`-service:<name>`) so excluded resources aren't even fetched, and it also runs as a post-load pass to keep both sides symmetric.

```bash
./drifthound scan \
  --tfstate ./terraform.tfstate \
  --use-explorer \
  --exclude-service iam \
  --exclude-service eks
```

`resource-explorer-2` is always excluded — Resource Explorer's own indexes and views can't live in Terraform code, so leaving them in would always produce false "unscoped" entries.

## Debugging

`--debug` prints every outgoing URL / S3 URI to stderr. Useful when a TFC scan returns 401, an S3 prefix returns nothing, or you want to confirm what the Resource Explorer query looks like:

```bash
./drifthound scan --tfc-org acme --tfc-workspace-prefix prod- --debug
# stderr:
#   tfc: GET https://app.terraform.io/api/v2/organizations/acme/workspaces?page[number]=1&...
#   tfc: GET https://archivist.terraform.io/v1/object/...
```

Errors are printed without cobra's usage dump — only the error itself goes to stderr.

## Resource Explorer prerequisites

`--use-explorer` requires AWS Resource Explorer to be enabled in the target account:

1. Create a Resource Explorer index in each region you want covered.
2. Promote one of them to a **multi-region aggregator** index.
3. Set a **default view** in the aggregator region — or pass `--explorer-view <arn>` to override.

drifthound auto-discovers the aggregator region via `ListIndexes`, so the `--aws-region` flag only controls the bootstrap call. The actual `Search` runs in the aggregator region regardless of where you start.

## Required IAM permissions

```
resource-explorer-2:ListIndexes
resource-explorer-2:GetDefaultView
resource-explorer-2:Search
```

For `--tfstate-s3`, also `s3:ListBucket` and `s3:GetObject` on the relevant buckets.

## Development

```bash
go test ./...
go build ./...
```

Integration tests run the real AWS path (Resource Explorer probe + Search +
diff) against [floci](https://floci.io) and the real Azure path (Resource
Graph probe + query + diff) against [floci-az](https://floci.io/floci-az/),
gated behind the `integration` build tag. CI runs them as a per-cloud matrix,
each with its emulator as a service container:

```bash
docker run -d -p 4566:4566 floci/floci:2.6.0      # AWS
docker run -d -p 4577:4577 floci/floci-az:0.18.0  # Azure
go test -tags integration -run Floci ./internal/scan
```

Setting `ARM_ENDPOINT` points the Azure collector at a non-public ARM endpoint
(the emulator, a private cloud) with a static bearer credential. GCP has no
integration tier: floci-gcp does not emulate Cloud Asset Inventory.

