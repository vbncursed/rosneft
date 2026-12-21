# Andrey Backend

Microservices backend for the Andrey 3D viewer. Heavy work (OBJ parsing,
glTF/GLB conversion, meshopt compression, KTX2 textures, LOD generation, blob
storage) lives here so the frontend can fetch compact binary assets instead
of 100+ MB ASCII files.

## Stack

- **Go 1.27.5** — modern stdlib (`slices`, `maps`, `cmp`, `slog`, `errors.AsType`, `wg.Go`, `strings.SplitSeq`)
- **gRPC** — internal service-to-service
- **REST + OpenAPI 3.2.0** — gateway → frontend (schema-first, `oapi-codegen` generates Go server stubs; frontend generates TS client from the same spec)
- **PostgreSQL 18.7** — catalog + auth persistence (shared instance, separate tables / goose version table)
- **Redis 8.12.0** — async conversion job queue (Streams) + auth sessions (opaque tokens, DB 1)
- **Auth** — argon2id passwords, TOTP 2FA, WebAuthn passkeys, multi-role RBAC, opaque Redis sessions (`auth-service` + `twofa-service` + `passkey-service`)
- **Local FS** — blob storage behind `BlobStore` interface (S3-ready)
- **Cobra + Viper** — CLI / config (flag > env > file > default)
- **gltfpack** (built from `zeux/meshoptimizer` in the worker image) — meshopt / KTX2 / LOD encoder

Every module pins `go 1.27.5` and every service image builds from
`golang:1.27.5-alpine`. See [Toolchain & dependencies](#toolchain--dependencies)
for the full pinned-version matrix.

## Services

| Service           | Purpose                                                          | Internal       | External           | RPCs / routes |
| ----------------- | ---------------------------------------------------------------- | -------------- | ------------------ | ------------- |
| `gateway-service` | REST/OpenAPI + scene bundle + SSE + auth middleware + ETag/Brotli | —             | `:8080`            | HTTP paths    |
| `catalog-service` | Territory + model + artifact + placement registry (+ territory admins) | gRPC `:9001` | —                | 48 gRPC       |
| `content-service` | Documents + panoramas anchored to a territory (non-geometry media) | gRPC `:9007` | —                  | 7 gRPC        |
| `auth-service`    | Users, multi-role RBAC, sessions, freeze/soft-delete (2FA → twofa) | gRPC `:9004`   | —                  | gRPC          |
| `twofa-service`   | TOTP 2FA: secrets, recovery codes, verify + lockout              | gRPC `:9006`   | —                  | 6 gRPC        |
| `passkey-service` | WebAuthn passkeys: credentials, ceremonies, assertion verify     | gRPC `:9008`   | —                  | 6 gRPC        |
| `mesh-service`    | OBJ → GLB + meshopt + KTX2 + LOD (`mesh-api` + `mesh-worker`)    | gRPC `:9002`   | —                  | 2 gRPC        |
| `upload-service`  | Resumable chunked uploads (gRPC streaming)                       | gRPC `:9003`   | —                  | 5 gRPC        |
| `asset-service`   | Binary artifact server (Range / ETag / immutable cache)          | HTTP `:8081`   | (via gw proxy)     | 2 HTTP + health |
| `audit-service`   | Append-only journal + capture triggers + checkpoint digests       | gRPC `:9009`   | —                  | gRPC          |

Per-service READMEs: [gateway](services/gateway-service/README.md) ·
[catalog](services/catalog-service/README.md) ·
[content](services/content-service/README.md) ·
[auth](services/auth-service/README.md) ·
[twofa](services/twofa-service/README.md) ·
[passkey](services/passkey-service/README.md) ·
[mesh](services/mesh-service/README.md) ·
[upload](services/upload-service/README.md) ·
[asset](services/asset-service/README.md) ·
[audit](services/audit-service/README.md).

`gateway` is the only service published on the host. `catalog`, `content`,
`auth`, `twofa`, `passkey`, `mesh-api`, `upload`, `asset`, and `audit` bind to the
internal Compose network only — their ports are reachable from sibling services
by service name (`catalog:9001`, `content:9007`, `auth:9004`, `passkey:9008`, …)
but not from the host.

`twofa` and `passkey` are the exception to "reachable from sibling services": they
trust the `user_id` they are sent, so they sit on their own Compose network,
`identity`, shared only with `gateway`, `auth`, `postgres`, `redis` and
`prometheus` (and with each other, which is a known limit).

Each service owns a README with its full endpoint and env-var tables. The
gateway's public HTTP surface (incl. `/api/auth/*`) is browsable as Swagger at
`http://localhost:8080/docs`.

## Frontend-facing performance features

These live in `gateway-service` and `mesh-service` and feed the corresponding
frontend tasks listed in `documentation/`:

- **Scene bundle endpoint** — `GET /api/territories/{slug}/scene` aggregates
  territory + LOD0 artifact + placements + model options in one round trip.
- **SSE conversion stream** — `GET /api/jobs/{id}/events` replaces 4-second
  client polling with a live event stream.
- **Auth + RBAC** — `/api/auth/*` (login/2FA/me/admin) plus a gateway
  middleware that authenticates the Bearer token via `auth-service` and gates
  every mutating `/api/*` route on a per-route permission.
- **ETag + 304** on JSON endpoints; **Brotli/gzip** content negotiation.
- **Meshopt** mesh compression (default on), **KTX2** textures (opt-in),
  **LOD** generation (opt-in via `MESH_LOD_RATIOS`) — see
  [`services/mesh-service/README.md`](services/mesh-service/README.md).
- **Cache-Control: immutable** + ETag on `/api/assets/{hash}` blobs.

## Layout

```
backend/
├── go.work               # ties all modules together for local dev
├── proto/                # .proto + generated Go (own go.mod)
├── pkg/                  # shared libs (own go.mod)
└── services/             # one go.mod per service
    ├── gateway-service/  # REST edge + auth middleware (cmd/gateway)
    ├── catalog-service/  # Postgres registry: territories/models/artifacts/placements (cmd/catalog)
    ├── content-service/  # documents + panoramas (cmd/content)
    ├── auth-service/     # users/RBAC/sessions (cmd/auth)
    ├── twofa-service/    # TOTP 2FA (cmd/twofa)
    ├── passkey-service/  # WebAuthn passkeys (cmd/passkey)
    ├── mesh-service/     # cmd/mesh-api + cmd/mesh-worker
    ├── upload-service/   # chunked uploads (cmd/upload)
    ├── asset-service/    # blob server (cmd/asset)
    └── audit-service/    # append-only audit journal (cmd/audit)
```

## Toolchain & dependencies

### Go toolchain

| Where | Value |
| --- | --- |
| `go.work` + all 12 `go.mod` files | `go 1.27.5` |
| every service `Dockerfile` build stage | `golang:1.27.5-alpine` |
| `.github/workflows/backend.yml` | golangci-lint v2.16.0 |
| runtime images | `gcr.io/distroless/static` (all services except mesh-worker) |
| `mesh-worker` runtime image | `gcr.io/distroless/cc-debian12:nonroot` (glibc + libstdc++ for `gltfpack`) |

No `toolchain` directive is pinned — the `go` line is the floor, and CI/dev use
whatever ≥1.27.5 toolchain is installed. Bump procedure:

```bash
# 1. bump the language version everywhere
sed -i '' 's/^go 1\.27\.5$/go 1.27.X/' go.work pkg/go.mod proto/go.mod services/*/go.mod
sed -i '' 's/golang:1\.27\.5-alpine/golang:1.27.X-alpine/' services/*/Dockerfile*
# 2. refresh dependencies per module
for m in pkg proto services/*; do (cd $m && GOWORK=off go get -u ./... && GOWORK=off go mod tidy); done
# 3. deps used only by `//go:build integration` files (testcontainers) are NOT
#    reachable from ./..., not even with -t — the build tag has to be named
for m in pkg proto services/*; do (cd $m && GOWORK=off go get -u -t -tags=integration ./... && GOWORK=off go mod tidy); done
# 4. verify — the whole gate, not just build/test/lint
make check
# 5. confirm nothing direct is left behind
for m in pkg proto services/*; do (cd $m && GOWORK=off go list -m -u \
  -f '{{if and .Update (not .Indirect)}}{{.Path}} {{.Version}} -> {{.Update.Version}}{{end}}' all); done | sort -u
```

> `sed` on `Dockerfile*`, not `Dockerfile`: `mesh-service` splits its build
> into `Dockerfile.api` and `Dockerfile.worker`, so a plain `-name Dockerfile`
> leaves two stages on the old image and nothing fails until a build runs.

> `go get -u` must run **per module**, not through the workspace. With
> `go.work` active, `go get` resolves the sibling `backend/pkg` and
> `backend/proto` modules from the proxy instead of the local `replace`
> targets and rewrites their `require` lines to real pseudo-versions. Keep them
> at the placeholder `v0.0.0` — the `replace ... => ../../pkg` directives are
> what actually resolve them.

### Shared dependencies (identical version across every module that uses them)

| Module | Version | Used by | Role |
| --- | --- | --- | --- |
| `google.golang.org/grpc` | v1.86.0 | all | Service-to-service transport |
| `google.golang.org/protobuf` | v1.36.12 | proto, auth, catalog, content, mesh | Generated message runtime |
| `github.com/spf13/cobra` | v1.10.2 | all services | CLI root command |
| `github.com/spf13/viper` | v1.21.0 | all services | Layered config (flag > env > default) |
| `github.com/jackc/pgx/v5` | v5.13.0 | pkg, auth, audit, catalog, content, passkey, twofa | Postgres driver + pool |
| `github.com/pressly/goose/v3` | v3.30.2 | auth, audit, catalog, content, passkey, twofa | Embedded SQL migrations |
| `github.com/redis/go-redis/v9` | v9.24.1 | pkg, auth, mesh, passkey, twofa | Streams (mesh) / sessions / ceremony + rate-limit state |
| `github.com/prometheus/client_golang` | v1.25.0 | pkg, auth, mesh, twofa, upload | `/metrics` exposition |
| `github.com/gojuno/minimock/v3` | v3.5.0 | all services (test) | Generated interface mocks |
| `github.com/stretchr/testify` | v1.12.1 | all (test) | `suite` grouping only |
| `gotest.tools/v3` | v3.5.2 | all (test) | `assert` — the actual assertions |

Goose v3.30.1 supports `github.com/mfridman/interpolate` v0.2.0, fixing the
build incompatibility that kept Goose v3.30.0 on interpolate v0.0.2.

### Per-module direct dependencies

| Module | Beyond the shared set above |
| --- | --- |
| `pkg` | `alicebob/miniredis/v2` v2.41.0 (Redis tests) |
| `proto` | — (grpc + protobuf only) |
| `gateway-service` | `andybalholm/brotli` v1.3.0 · `getkin/kin-openapi` v0.154.0 · `go-chi/chi/v5` v5.5.0 · `go-chi/cors` v1.2.2 · `oapi-codegen/runtime` v1.10.0 · `samber/slog-chi` v1.19.1 · `golang.org/x/sync` v0.25.0 |
| `catalog-service` | — |
| `content-service` | — |
| `auth-service` | `golang.org/x/crypto` v0.62.0 (argon2id) |
| `twofa-service` | `pquerna/otp` v1.5.0 (TOTP) |
| `passkey-service` | `go-webauthn/webauthn` v0.18.2 |
| `mesh-service` | `qmuntal/gltf` v0.29.0 (GLB writer) |
| `upload-service` | — |
| `asset-service` | — (does not import `proto`; HTTP-only) |

### 2026-12-21 refresh (Go modules and toolchain)

Updated Go to 1.27.5 across the workspace, all 12 modules and all service
build stages. The CI lint pin moved to golangci-lint v2.16.0. Module updates
include gRPC v1.86.0, kin-openapi v0.154.0, oapi-codegen/runtime v1.10.0,
minimock v3.5.0 and golang.org/x/crypto v0.62.0.

### 2026-11-30 refresh (Go modules)

Updated `go-redis/v9` from v9.24.0 to v9.24.1 in every module that uses it.
Checked existing direct and indirect requirements in all 12 modules against
their latest versions; the remaining requirements and Go 1.27.4 stay unchanged.

### 2026-11-27 refresh (Go modules)

Refreshed requirements across all 12 modules on Go 1.27.4. Direct updates
include Goose v3.30.2, go-redis v9.24.0, OpenAPI runtime v1.9.1 and miniredis
v2.41.0. Transitive updates include `golang.org/x/net` v0.63.0 and the
2026-11-23 `genproto/googleapis/rpc` revision.

### 2026-11-17 refresh (Go modules)

Updated existing requirements to the latest published versions within their
current module paths across all 12 modules, including integration-test
dependencies. Go 1.27.4 and the local `pkg`/`proto` replacements stay unchanged.

| Dependency | From → To |
| --- | --- |
| `github.com/jackc/pgx/v5` | v5.12.0 → v5.13.0 |
| `github.com/pressly/goose/v3` | v3.30.0 → v3.30.1 |
| `golang.org/x/crypto` | v0.58.0 → v0.59.0 |
| `github.com/jackc/puddle/v2` | v2.2.3 → v2.2.4 |
| `github.com/magiconair/properties` | v1.18.12 → v1.18.13 |
| `github.com/mfridman/interpolate` | v0.0.2 → v0.2.0 |
| `github.com/moby/moby/api` | v1.56.1 → v1.57.0 |
| `github.com/moby/moby/client` | v0.6.2 → v0.6.3 |
| `github.com/prometheus/common` | v0.73.1 → v0.74.0 |
| `google.golang.org/genproto/googleapis/rpc` | 20261110-09e21b237f2c → 20261116-fd2c7689a808 |

### 2026-11-10 refresh (Go modules)

Updated direct and indirect requirements across all 12 modules, including
`andybalholm/brotli` 1.3.0, `getkin/kin-openapi` 0.153.0,
`testcontainers-go` 0.45.0, `golang.org/x/image` 0.48.0 and
`golang.org/x/sync` 0.25.0. The local `pkg` and `proto` replacements and
Go 1.27.4 remain unchanged.

### 2026-11-27 refresh (Compose images)

| Image | Version |
| --- | --- |
| `postgres` | 18.7, also used by integration tests |
| `redis` | 8.12.0, also used by integration tests |
| `prom/prometheus` | v3.16.0, also used by `promtool` in `ops/Makefile` |
| `prom/alertmanager` | v0.35.1 |

PostgreSQL 19 requires a major-version migration of the persistent volume.
Redis 8.12 raises the RDB format version from 15 to 17. Install the updated
`ops/deploy/deploy.sh` as `/usr/local/sbin/andrey-deploy` on the deployment
host before the first 8.12 rollout. Compose rejects a SHA-based deploy from
the old runner before any containers change. The updated runner keeps the
newer Redis image during automatic rollback or manual redeployment of an
older application SHA.

### 2026-10-30 refresh (compose images)

| Image | From → To |
| --- | --- |
| `redis` | 8.10.2 → **8.10.3** |
| `prom/prometheus` | v3.15.0 → **v3.15.1** (also the `PROMTOOL` image in `ops/Makefile`) |
| `prom/alertmanager` | v0.34.1 → **v0.34.2** |

`postgres` 18.6, `golang` 1.27.4-alpine and `node` 26-alpine were the pins at the time of this refresh.
`debian:12-slim` and the distroless `*-debian12` images stay on Debian 12 (the gltfpack build and the
mesh-worker runtime must share a glibc).

### 2026-10-20 refresh (Go 1.27.4)

| Dependency / tool | From → To | Note |
| --- | --- | --- |
| Go | 1.27.2 → **1.27.4** | `go.work`, all 12 `go.mod`, every build stage `golang:1.27.4-alpine` |
| `getkin/kin-openapi` | 0.149.0 → **0.151.0** | gateway |
| `go-chi/chi/v5` | 5.3.2 → **5.5.0** | gateway |
| indirect | | `genproto/googleapis/rpc` 20261019, `go-winio` 0.6.4, `purego` 0.11.2, `philhofer/fwd` 1.2.1 |

Every other direct dependency was already current. Upgraded as in the 2026-10-12
section: every `Require` entry of each `go.mod` at `@latest`, per module with the
workspace off. `make -C backend check` is green on all 12 modules.

### 2026-10-12 refresh (Go 1.27.2)

| Dependency / tool | From → To | Note |
| --- | --- | --- |
| Go | 1.27.1 → **1.27.2** | `go.work`, all 12 `go.mod`, every build stage `golang:1.27.2-alpine` |
| `google.golang.org/grpc` | 1.83.2 → **1.84.0** | No longer held: the GO-2026-6443 record (modified 2026-10-06) marks only `1.84.0-dev` pseudo-versions before the fix as affected, and the tagged v1.84.0 sorts after it. govulncheck is clean on all 12 modules. The Dependabot ignore for 1.84.x is gone |
| `pressly/goose/v3` | 3.28.0 → **3.29.0** | Requires grpc 1.84.0 in its module graph, so it could not move while grpc was held |
| `prometheus/client_golang` | 1.24.1 → **1.25.0** | |
| `redis/go-redis/v9` | 9.22.0 → **9.23.0** | |
| `golang.org/x/crypto` / `x/sync` / `x/image` | 0.57.0 → **0.58.0** / 0.23.0 → **0.24.0** / 0.46.0 → **0.47.0** | |
| OpenAPI spec | 3.0.3 → **3.2.0** | `api/openapi.yaml`. 3.1+ has no `nullable`: the seven uses became `type: [T, "null"]`. Changing the version line alone makes oapi-codegen drop the pointer silently (`groupId` turned from `*int64` into `int64`); with the type lists the regenerated stubs differ only in comments. `spec_test.go` pins the version and the null type on `/openapi.json` |

Dependencies were upgraded by name per module, as in the 2026-09-29 section
below, this time with every `Require` entry of `go.mod` at `@latest`, indirect
ones included.

### 2026-09-29 refresh (Go 1.27.1)

| Dependency / tool | From → To | Note |
| --- | --- | --- |
| `google.golang.org/grpc` | v1.83.2 → **held** | v1.84.0 is the newest release and is **affected by GO-2026-6443** (server panic on a missing `:authority`/`Host`); 1.83.2 carries the fix, 1.84.x does not yet. govulncheck flags it as reachable through `grpc.Server.Serve`, so `make check` fails on 1.84.0. Move once a release outside the advisory's ranges ships |
| `andybalholm/brotli` | 1.2.4 → **1.2.5** | |
| `go-webauthn/webauthn` | 0.18.1 → **0.18.2** | |
| indirect | | `prometheus/common` 0.72.0, `klauspost/compress` 1.20.1, `go.uber.org/atomic` 1.12.0, genproto, `purego`, `go-ansiterm` |
| golangci-lint (CI pin) | 2.13.2 → **2.14.0** | 0 issues in all 12 modules, no new findings |
| compose images | | `redis` 8.10.1 → 8.10.2, `prom/prometheus` v3.14.0 → v3.15.0, `prom/alertmanager` v0.33.1 → v0.34.1; `postgres` 18.6 already latest |

Every other direct dependency was already current. **`go get -u ./...` now
fails with `SECURITY ERROR … checksum mismatch` on `github.com/vbncursed/rosneft@v1.0.0`**:
`-u` asks the proxy for the newest version of the `replace`d `backend/pkg`/`backend/proto`,
which resolves through the repository root, and its `v1.0.0` tag no longer
matches what sum.golang.org recorded. Do not switch verification off; upgrade the
direct requires by name instead, which never queries the local modules:

```bash
for m in services/*; do (cd $m && GOWORK=off go mod edit -json \
  | python3 -c 'import json,sys;print("\n".join(r["Path"] for r in json.load(sys.stdin)["Require"] if not r.get("Indirect") and "vbncursed/rosneft" not in r["Path"]))' \
  | GOWORK=off xargs go get -u && GOWORK=off go mod tidy); done
```

Not moved, on purpose — each is a migration, not a bump: `gltfpack` is built from
meshoptimizer **v0.22** against basis_universal 1.16.4 (latest is v1.3, and the
basisu pairing is load-bearing, see `Dockerfile.worker`); build and runtime bases
stay on Debian 12 (`debian:12-slim`, `distroless/*-debian12`).

### Notable version moves in the 1.27.1 refresh

| Dependency / tool | From → To | Note |
| --- | --- | --- |
| Go | 1.27.0 → **1.27.1** | `go.work`, all 12 `go.mod`, every build stage `golang:1.27.1-alpine` |
| `jackc/pgx/v5` | 5.10.0 → **5.11.0** | `pgx.Rows` gained `TypeMap()` — nothing here implements `Rows` itself; `db`-tag matching became case-insensitive — no code here maps rows by name |
| `pressly/goose/v3` | 3.27.3 → **3.28.0** | Changes are CLI / MySQL / ClickHouse only. Pulls the Azure SDK into the module *graph* (for its `azuresql` CLI driver); nothing of it is built |
| `golang.org/x/crypto` | 0.55.0 → **0.57.0** | argon2id path unaffected |
| `golang.org/x/sync` | 0.22.0 → **0.23.0** | |
| `andybalholm/brotli` | 1.2.3 → **1.2.4** | |
| `go-webauthn/webauthn` | 0.18.0 → **0.18.1** | |
| `oapi-codegen` (generator) | 2.7.0 → **2.8.0** | Regenerated stubs: `JobStatus` enum constants are now type-prefixed (`JobStatusFailed`, …; nothing referenced the old names), path params pass `ValueIsUnescaped` so an already-decoded chi param is not decoded twice, operation comments gained the Go name. The embedded spec decompresses byte-identical |
| golangci-lint (CI pin) | 2.13.1 → **2.13.2** | |
| buf / govulncheck | 1.72.0 → **1.73.0** / 1.7.0 → **1.8.0** | `make proto-gen` output unchanged; plugins were already current (protoc-gen-go 1.36.12, protoc-gen-go-grpc 1.6.2), as was minimock 3.4.7 |

grpc, protobuf, chi, redis, testcontainers, testify, gotest.tools, minimock,
kin-openapi and `oapi-codegen/runtime` were already on their latest releases,
and no direct dependency has a newer major (`/vN`) module.

### Notable version moves in the 1.27.0 refresh

| Dependency | From → To | Note |
| --- | --- | --- |
| Go | 1.26.5 → **1.27.0** | Language version in `go.work` and all 12 `go.mod`; every build stage now `golang:1.27.0-alpine` |
| `getkin/kin-openapi` | 0.146.0 → **0.149.0** | The embedded spec validator still round-trips (`make openapi-gen` unchanged) |
| `oapi-codegen/runtime` | 1.6.0 → **1.7.0** | Generated gateway stubs compile unchanged |
| `go-webauthn/webauthn` | 0.17.4 → **0.18.0** | Pre-1.0 minor; passkey register/login ceremonies unchanged |
| `qmuntal/gltf` | 0.28.0 → **0.29.0** | Pre-1.0 minor; GLB writer surface unchanged |
| `testcontainers-go` (+ `modules/postgres`) | 0.43.0 → **0.44.0** | Pre-1.0 minor. `go get -u ./...` does **not** reach it — it is test-only and needs naming explicitly |
| `stretchr/testify` | 1.11.1 → **1.12.1** | |
| `google.golang.org/grpc` | 1.83.0 → **1.83.2** | |
| `google.golang.org/protobuf` | 1.36.11 → **1.36.12** | |
| `golang.org/x/crypto` | 0.54.0 → **0.55.0** | argon2id path unaffected |
| `redis/go-redis/v9` | 9.21.0 → **9.22.0** | |
| `andybalholm/brotli` | 1.2.2 → **1.2.3** | Gateway compression middleware |
| `go-chi/chi/v5` | 5.3.1 → **5.3.2** | |

`make check` passes in full: gofmt, tidy drift, `GOWORK=off go vet`,
golangci-lint, `go test -race -shuffle=on`, govulncheck (0 vulnerabilities
reachable from our code).

Three lint findings were fixed on the way, and none of them came from this
refresh — all three reproduce on the pre-bump tree with the same
golangci-lint 2.13.1, which is newer than the one that recorded the previous
"byte-identical baseline" claim:

- `pkg/grpcutil` (×2, `prealloc`) — the option slices now go through
  `slices.Grow`, which preallocates for the variadic `extra` without giving up
  the readable composite literal.
- `gateway-service` `asset_proxy.go` (`staticcheck` SA1019) —
  `httputil.ReverseProxy.Director` is deprecated as of Go 1.26. Migrated to
  `Rewrite`. This is not a pure rename: `Director` **appends** to a
  caller-supplied `X-Forwarded-For`, while the new code calls
  `SetXForwarded()`, which **replaces** it with the real peer. Nothing
  downstream reads the header, and replacing matches the posture
  `bootstrap/transport.go` already documents for the inbound side. The proxy
  had no tests at all; it now has two.
- `auth-service` `bootstrap/migrate.go` (`gofumpt`) — a missing blank line
  after a single-line function body. `make fmt-check` uses `gofmt -s`, which
  does not see this; only golangci-lint's formatter does.

## Local development

```bash
make compose-up    # build images, start postgres + redis + all services
make compose-logs  # tail logs
make compose-down  # stop everything

make build         # build all binaries to ./bin/
make test          # go test -race across modules (suite + gotest.tools/v3/assert)
make lint          # golangci-lint across modules
make tidy          # go mod tidy across modules
make proto-gen     # buf generate (after .proto files are added)
make openapi-gen   # oapi-codegen for gateway
```

## Conventions

- Clean Architecture + DDD per service: `domain/`, `service/`, `storage/`,
  `transport/`, `bootstrap/`.
- One file per method in storage / service / api layers; the package's
  named file (`pgstorage.go`, `mesh.go`, `students_api.go`) holds the
  storage interface / constructor / wiring.
- 200-line cap per file (reviewed by hand on the backend).
- Tests use `testify/suite` for grouping + `gotest.tools/v3/assert` for
  assertions.
- See [`CLAUDE.md`](CLAUDE.md) for architecture rules and modern Go idioms.
