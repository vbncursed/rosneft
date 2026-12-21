# mesh-service

OBJ → GLB conversion pipeline backed by Redis Streams. Ships **two binaries**
from the same module:

- **`mesh-api`** — gRPC façade for `SubmitConversion(kind, slug)` / `GetJob`.
  Writes a Pending job row to Redis + enqueues the job ID on the stream.
- **`mesh-worker`** — long-running consumer that reads the stream, fetches the
  source ZIP archive from BlobStore by hash, extracts it, parses OBJ + MTL +
  textures, builds a glTF, then runs an optional `gltfpack` post-process pass:
  - **Meshopt mesh compression** (`EXT_meshopt_compression`) — default on
  - **KTX2 / Basis Universal textures** (`KHR_texture_basisu`) — default on
  - **LOD generation** — default on via `MESH_LOD_RATIOS`
  Persists each LOD GLB to the shared BlobStore and registers each as an
  artifact in catalog (`territory_artifacts` or `model_artifacts`, chosen by
  the job's `Kind`). Also runs an in-process reconciler that auto-queues any
  territory or model whose LOD0 artifact is missing.

## gRPC API (`mesh-api`)

`service MeshService` (`proto/rosneft/mesh/v1/mesh.proto`) — two RPCs,
implemented in `internal/transport/grpcapi/`:

| RPC | Request → Response | Description |
| --- | --- | --- |
| `SubmitConversion` | `SubmitConversionRequest{kind, slug}` → `SubmitConversionResponse{job}` | Validates `kind` (`KIND_TERRITORY`/`KIND_MODEL`) + `slug`, persists a `JOB_STATUS_PENDING` job, pushes the job ID onto the Redis stream, and returns the job state immediately. Conversion runs asynchronously in `mesh-worker`. |
| `GetJob` | `GetJobRequest{id}` → `GetJobResponse{job}` | Returns the current state of one conversion job. The `Job` carries `status`, `progress` (0..1), `stage`, plus `error_message` when failed and `artifact_hash` (LOD0) when succeeded. The gateway polls this to drive its `/api/jobs/{id}/events` SSE stream. |

`Kind` discriminates only the destination artifact table — the conversion
pipeline is identical for territories and models.

## Layout

```
internal/
  bootstrap/      # config → clients → server/worker (one file per dependency)
  config/         # Viper layered config, MESH_* env vars
  domain/         # Kind, ConversionTarget, Artifact, Job, Vec3,
                  # ConversionResult, errors
  storage/        # Redis Streams + job table; redis.go owns the connection,
                  # one method per file (enqueue_job.go, save_job.go, …)
  catalog/        # gRPC client to catalog-service (get_target.go,
                  # list_targets.go, has_lod0.go, register_artifact.go,
                  # rescale_placements.go — one method per file)
  service/        # mesh.go has the queue/catalog/converter/blobs interfaces
                  # + constructor; one method per file (submit_conversion.go,
                  # process_job.go, reconcile_missing_artifacts.go, …)
  transport/      # grpcapi/ gRPC handlers (one file per RPC)
  worker/         # consume loop wiring service.ProcessJob into the stream
  converter/      # parse_obj.go, parse_mtl.go, normalize.go, write_glb.go,
                  # compress_step.go, convert_lods.go (LOD fan-out)
  compression/    # gltfpack-backed Optimizer
                  # compression.go: Compressor interface + Optimizer struct +
                  #   functional options (WithMeshopt, WithKTX2)
                  # compress.go: Compress(ctx, glb) — meshopt + KTX2 pass
                  # simplify.go: Simplify(ctx, glb, ratio) — LOD pass
                  # available.go: startup preflight against gltfpack binary
```

## Conversion pipeline

1. Frontend `POST /api/territories` (or `/api/models`) with a `sourceBlobHash`
   → gateway upserts the entity in catalog and calls
   `mesh-api.SubmitConversion(kind, slug)`. (Standalone re-runs also arrive via
   the reconciler.)
2. `mesh-api` writes a Pending job row to Redis + `XADD`s the job ID onto the
   stream `rosneft:mesh:jobs`.
3. `mesh-worker` consumes the stream via consumer group `mesh-workers`
   (`XREADGROUP`, batches of 16, `MESH_BLOCK_TIMEOUT` block):
   - Marks the job Running.
   - Resolves the catalog target (`GetTarget(kind, slug)` → `source_blob_hash`).
   - Fetches the source ZIP from BlobStore by hash, extracts it to a tmp dir
     (preserving layout; skips `__MACOSX/` + AppleDouble `._*` entries), then
     recursively finds the first `.obj`.
   - Streaming OBJ parser (positions, UVs, faces, fan-triangulation, Z-up→Y-up,
     V-flip, `usemtl` grouping) → dedup `(v_idx, vt_idx)` pairs.
   - MTL parser (`Kd`, `d`/`Tr`, `map_Kd`) → per-material glTF primitive sharing
     one position/UV buffer; PBR baseColorFactor + optional baseColorTexture.
   - Texture cache deduplicates images shared across materials.
   - Normalize (center, scale to maxDim=2). Emit GLB.
   - **Meshopt compression** + **KTX2** via `gltfpack -cc -tc` (when enabled;
     always with `-noq -kn -km -ke`). Textures are encoded one at a time
     (`-tj 1`) and capped at `MESH_TEXTURE_MAX_SIZE` per side (`-tl`): the
     Basis encoder holds a whole decoded texture per thread, and gltfpack's
     default of a thread per core OOM-killed a 4-core/8 GB host on three
     8192² textures.
   - **LOD fan-out** — for each ratio in `MESH_LOD_RATIOS`, run
     `gltfpack -si <ratio>` on the LOD0 GLB to produce LOD1, LOD2, …. A failed
     LOD pass is logged and skipped — LOD0 still ships.
4. Worker writes each LOD GLB to BlobStore and registers it (step 5). For
   territories, right after LOD0 is registered it calls
   `RescaleTerritoryPlacements(slug, newMaxAxis)` so existing placements stay
   1:1 with the replacement mesh: placements never move for a mesh that was not
   published. A failure or worker death after LOD0 is retried by the reconciler
   (a Running job with no write inside `TargetLockTTL` counts as dead);
   the catalog applies a pending baseline once, so the repeat is a no-op (models
   carry no placements).
5. Worker writes each LOD GLB to BlobStore (content-addressed, SHA-256 filename)
   and `RegisterArtifact`s each as a separate `Artifact{LOD: N}` into
   `territory_artifacts` or `model_artifacts` per `Job.Kind`. The job is marked
   Succeeded with the LOD0 hash. Progress bumps at coarse stages
   (`fetching`→`extracting`→`parsing`→encode→`lod-N`→`registering`).
6. Failed jobs are **not** acked, so another consumer can reclaim them.

### Reconciler

Runs in-process alongside the consume loop (`bootstrap/run_worker.go`). An
initial pass (up to 5 retries with backoff, since catalog gRPC may still be
coming up) plus a **5-minute ticker** (`reconcileTickInterval`). Each pass
`ListTargets` over every territory + model and, for any without a LOD0
artifact, or whose LOD0 has no plain GLB copy (`HasLOD0` returns both; this
backfills targets converted before the compatible export, one reconversion
each, one target per pass and only while no other job is live, +≈3× LOD0 disk), calls `SubmitConversion`.
A pass also runs right after every **successful** job (the worker pokes a
capacity-1 channel without blocking, so a burst coalesces into one pass), so a
succeeding backfill backlog drains back to back, about one conversion per
target (≈1 min), instead of one per 5 minutes. It stops by itself: a pass that
finds nothing queues no job, so no further signal. A failed job sends no
signal, and a backfill whose latest job failed waits `BackfillRetryAfter`
(5 min) before it is tried again, so a failing target neither spins nor
stalls the rest; the tick retries it. A job that succeeded under
`BackfillRetryAfter` ago yet left no plain copy means the catalog drops
`plain_hash` (an older image): that pass queues no backfill at all, so the skew
costs at most one reconversion per tick instead of a back-to-back loop. Idempotent — a no-op on a
fully-converted catalog. It is the belt-and-suspenders backstop for
conversions that were never queued or that crashed mid-flight.

**Backfill jobs are marked and their failure is hidden.** A job the reconciler
queues for a target that already has its LOD0 (only the plain copy is missing),
when the target's latest job is absent, succeeded or itself a backfill, carries
`Job.Backfill` (`backfill` in the Redis job hash; absent on jobs from the
previous release, which read false). `ListTargetJobs` (so `GET /api/jobs`)
drops a job that is `Failed` *and* `Backfill`: the viewer of that target works,
and the console must not paint it red. A queued or running backfill is listed
as converting. The failure is logged by `markFailed` (`process: backfill failed`
with `job_id`, `kind`, `slug`, `on_source`, `err`). The reconciler and
`SubmitConversion` read the index unfiltered, so `FailedOnSource` still stops
the requeue loop and an infrastructure failure still retries on the next tick.
Unmarked, and so failing visibly as before: a first conversion (no LOD0), every
user-triggered job (create, `replace-source`), and a reconciler retry of a job
that neither succeeded nor was a backfill (a failed or abandoned
`replace-source`, whose retry converts the new bytes). A user submit that lands
on a live backfill is handed that job and clears the mark (`ClearBackfill`, one
`HSET`); `SaveJob` writes `backfill` only when it creates the job, so a worker's
or a progress tick's copy never writes it back. `GET /api/jobs/{id}/events`
reads the job by id and is unaffected.

## Optional optimisations

All three default **on** and are individually toggleable via env vars. Only
KTX2 needs frontend wiring — meshopt decodes automatically, and a frontend
without LOD support just keeps using LOD0.

| Optimisation | Flag | Frontend requirement |
| --- | --- | --- |
| Meshopt | `MESH_MESHOPT_ENABLED=true` (default) | none — drei's `useGLTF` auto-registers `MeshoptDecoder` |
| KTX2 / Basis | `MESH_KTX2_ENABLED=true` (default) | `KTX2Loader` registered explicitly via `useGLTF.setKTX2Loader(...)` — drei does NOT auto-register it |
| LOD | `MESH_LOD_RATIOS=0.5,0.25` (default) | Use `getArtifact(slug, lod)` per level, or drei `<Detailed>`. Frontend without LOD support keeps using LOD0 — additional LODs are simply unused. |

When all three are off, the worker emits raw GLB and registers a single
LOD0 artifact — backwards-compatible with frontends that have no decoders.

## Configuration

All env vars are prefixed `MESH_`. Defaults shown.

| Var | Default | Purpose | Used by |
| --- | --- | --- | --- |
| `MESH_GRPC_ADDR` | `:9002` | gRPC listener | `mesh-api` |
| `MESH_REDIS_ADDR` | `redis:6379` | Redis Streams backend (required) | both |
| `MESH_REDIS_DB` | `0` | Redis DB number | both |
| `MESH_CATALOG_GRPC_ADDR` | `catalog:9001` | catalog-service backend (required for worker) | `mesh-worker` |
| `MESH_BLOB_DIR` | *(required)* | BlobStore root (source ZIPs + output GLBs) | `mesh-worker` |
| `MESH_WORKER_NAME` | `mesh-worker-1` | Consumer-group instance | `mesh-worker` |
| `MESH_BLOCK_TIMEOUT` | `5s` | XREADGROUP block | `mesh-worker` |
| `MESH_MAX_CONCURRENT_JOBS` | `1` | Parallel conversions per worker; `0` → `GOMAXPROCS`. Each runs its own gltfpack (4.0 GB peak measured on three 8192² textures), so raise it only with the memory to match | `mesh-worker` |
| `MESH_MESHOPT_ENABLED` | `true` | EXT_meshopt_compression (`MESH_DRACO_ENABLED` still read for one release, with a deprecation warning) | `mesh-worker` |
| `MESH_KTX2_ENABLED` | `true` | KHR_texture_basisu (frontend KTX2Loader required) | `mesh-worker` |
| `MESH_TEXTURE_MAX_SIZE` | `8192` | Longer-side cap for KTX2 textures, in pixels (`gltfpack -tl`); `0` = none. Encoder memory grows with the pixel count | `mesh-worker` |
| `MESH_GLTFPACK_BIN` | `gltfpack` | Path/name of gltfpack binary (`MESH_DRACO_BIN` still read for one release, with a deprecation warning) | `mesh-worker` |
| `MESH_LOD_RATIOS` | `0.5,0.25` | Comma-separated ratios for extra LODs; each drives both `-si` (triangles) and `-ts` (texture side). LOD0 always = full quality. Requires `MESH_KTX2_ENABLED` for `-ts` to bite | `mesh-worker` |
| `MESH_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` | both |
| `MESH_LOG_FORMAT` | `json` | `json` / `text` | both |
| `MESH_SHUTDOWN_TIMEOUT` | `30s` | Graceful drain | both |

## Run locally

Redis required:

```bash
docker run -d --name redis -p 6379:6379 redis:8.12.0
```

Then from `backend/`:

```bash
make build

./bin/mesh-api  --grpc-addr :9002 --redis-addr localhost:6379

MESH_KTX2_ENABLED=true MESH_LOD_RATIOS=0.5,0.25 ./bin/mesh-worker \
  --redis-addr localhost:6379 \
  --catalog-grpc-addr localhost:9001 \
  --blob-dir $(pwd)/data/blob
```

The encoder settings are environment-only: `meshopt-enabled`, `ktx2-enabled`,
`gltfpack-bin` and `lod-ratios` have no Cobra flag, so `--ktx2-enabled=…` and
`--lod-ratios=…` are rejected as unknown flags.

Source files arrive as content-addressed ZIP blobs in the same `--blob-dir`
(written by upload-service); there is no host-mounted source directory.

For local meshopt/KTX2/LOD encoding install gltfpack: build it from
`zeux/meshoptimizer` (CMake target `gltfpack`) or grab a release binary
from <https://github.com/zeux/meshoptimizer/releases>. The Compose image
builds it from source. To skip post-processing locally, set
`MESH_MESHOPT_ENABLED=false MESH_KTX2_ENABLED=false MESH_LOD_RATIOS=` in the
environment.

## Tests / benchmarks

```bash
make test
go test -bench=. -benchmem ./internal/converter/
```

OBJ parser benchmarks: ~5 allocs/op, ~260–330 MB/s on Apple M3.

## Toolchain & dependencies

Go **1.27.5** — `go 1.27.5` in `go.mod`, build stage `golang:1.27.5-alpine`.
Versions are pinned identically across every module in the workspace; see
[`backend/README.md#toolchain--dependencies`](../../README.md#toolchain--dependencies)
for the repo-wide matrix and the upgrade procedure.

| Module | Version | Role |
| --- | --- | --- |
| `github.com/gojuno/minimock/v3` | v3.5.0 | Generated interface mocks (test) |
| `github.com/prometheus/client_golang` | v1.25.0 | Prometheus `/metrics` exposition |
| `github.com/qmuntal/gltf` | v0.29.0 | glTF 2.0 / GLB encoder |
| `github.com/redis/go-redis/v9` | v9.24.1 | Conversion job queue (Streams) |
| `github.com/spf13/cobra` | v1.10.2 | CLI root command / flag definitions |
| `github.com/spf13/viper` | v1.21.0 | Layered config (flag > env > default) |
| `github.com/stretchr/testify` | v1.12.1 | `suite` grouping only (test) |
| `github.com/vbncursed/rosneft/backend/pkg` | v0.0.0 | Workspace module — shared libs (`replace` → `../../pkg`) |
| `github.com/vbncursed/rosneft/backend/proto` | v0.0.0 | Workspace module — generated gRPC stubs (`replace` → `../../proto`) |
| `google.golang.org/grpc` | v1.86.0 | gRPC transport |
| `google.golang.org/protobuf` | v1.36.12 | Generated protobuf message runtime |
| `gotest.tools/v3` | v3.5.2 | `assert` — the actual assertions (test) |
