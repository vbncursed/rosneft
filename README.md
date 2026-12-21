# Andrey 3D Viewer

Browser-native 3D viewer for very large OBJ models. Heavy work — OBJ parsing,
multi-material GLB conversion (with meshopt compression, KTX2 textures, and
LOD generation), texture optimisation, blob storage — happens server-side so
the browser fetches compact binary artifacts instead of 100+ MB ASCII files.

## Repository layout

```
andrey/
├── backend/            # Go 1.27.4 microservices (gateway, catalog, content, auth,
│                       #   twofa, passkey, mesh, upload, asset, audit)
├── frontend/           # Vite + React 19 SPA, Feature-Sliced (TanStack Router + react-three-fiber)
├── desktop/            # Electron desktop shell around the production SPA
├── ops/                # deployment + observability config (Prometheus, …)
├── docs/               # design specs and implementation plans
├── docker-compose.yml  # postgres, redis, every backend service, prometheus
└── CLAUDE.md           # repo-wide guidance for Claude Code
```

Each top-level package owns its own toolchain, build, and README.

## Components

### Frontend (`frontend/`)

Vite 8 + React 19 SPA (TanStack Router in `src/app/router/`, TanStack Query),
Tailwind 4, laid out Feature-Sliced (`app → pages → widgets → features →
entities → shared`) and built against the Claude Design project
`Design System.dc.html`. It is the catalog, the admin console, the account
pages and the territory viewer: converted GLBs rendered through
`@react-three/fiber`/`@react-three/drei` with progressive LOD, an in-scene
gizmo, placements, a saved measurement tool, equirect panoramas and PDF
overlays. Self-hosts the Draco and Basis decoders and PDF.js under `public/`,
along with the PWA shell (`sw.js`, `offline.html`, the manifest).
The [prebuilt PDF.js distribution](frontend/public/pdfjs) is marked as
third-party so GitHub omits it from the repository language breakdown. It was
`frontend-v2/` until 2026-09-17, when it replaced the previous SPA.

See [`frontend/README.md`](frontend/README.md) and
[`frontend/CLAUDE.md`](frontend/CLAUDE.md).

### Backend (`backend/`)

Go **1.27.4** multi-module workspace (`go.work`, 12 modules). Services:

| Service           | Purpose                                                       | Network            |
| ----------------- | ------------------------------------------------------------- | ------------------ |
| [`gateway-service`](backend/services/gateway-service/README.md) | REST + OpenAPI + scene bundle + SSE + auth middleware + ETag/Brotli | `:8080` (external)        |
| [`catalog-service`](backend/services/catalog-service/README.md) | Territory / model / artifact / placement registry             | gRPC `:9001` (internal)   |
| [`content-service`](backend/services/content-service/README.md) | Documents + panoramas anchored to a territory                 | gRPC `:9007` (internal)   |
| [`auth-service`](backend/services/auth-service/README.md)       | Users, multi-role RBAC, sessions                              | gRPC `:9004` (internal)   |
| [`twofa-service`](backend/services/twofa-service/README.md)     | TOTP 2FA: secrets, recovery codes, verify                     | gRPC `:9006` (internal)   |
| [`passkey-service`](backend/services/passkey-service/README.md) | WebAuthn passkeys: credentials, ceremonies, assertion verify  | gRPC `:9008` (internal)   |
| [`mesh-service`](backend/services/mesh-service/README.md)       | OBJ → GLB + meshopt + KTX2 + LOD (`mesh-api` + `mesh-worker`) | gRPC `:9002` (internal)   |
| [`upload-service`](backend/services/upload-service/README.md)   | Resumable chunked uploads (gRPC streaming)                    | gRPC `:9003` (internal)   |
| [`asset-service`](backend/services/asset-service/README.md)     | Binary artifact server (Range / ETag / immutable cache)       | `:8081` (via gw)          |
| [`audit-service`](backend/services/audit-service/README.md)     | Append-only journal + capture triggers + checkpoint digests    | gRPC `:9009` (internal)   |

Persistence: PostgreSQL 18.7 + Redis 8.12.0 Streams + local FS blob store
(S3-ready behind `BlobStore`). The mesh-worker container ships `gltfpack`
(built from `zeux/meshoptimizer`) for meshopt / KTX2 / LOD encoding.

See [`backend/README.md`](backend/README.md).

### Desktop (`desktop/`)

Electron shell that opens the production SPA in its own session partition, so
the frontend needs no desktop-specific build. The main process keeps an offline
copy of the SPA, `/api` snapshots for the territory screens and per-user blobs
on disk, and answers from them when the network is down; territories can be
pinned with **Save offline**. The session is Chromium's cookie, encrypted by the
OS keyring through Electron's `EnableCookieEncryption` fuse, which the build turns on.

See [`desktop/README.md`](desktop/README.md).

## Frontend ↔ backend performance features

Implemented across both sides; some are opt-in until both halves are wired:

| Feature | Backend | Frontend requirement |
| --- | --- | --- |
| Single-shot scene bundle | `GET /api/territories/{slug}/scene` | `sceneQuery(slug)` — the viewer route loads it once |
| SSE conversion stream | `GET /api/jobs/{id}/events` | `openJobStream` on the conversion page, the jobs poll as fallback |
| Project pagination | `?limit=&cursor=` + `X-Next-Cursor` | Send params when listing |
| ETag + 304 on JSON | always-on middleware | nothing — browsers handle automatically |
| Brotli/gzip JSON | always-on middleware | nothing — browsers handle automatically |
| Asset immutable cache | always-on middleware | nothing — browsers handle automatically |
| Meshopt mesh compression | `MESH_MESHOPT_ENABLED=true` (default) | nothing — drei's `useGLTF` auto-registers `MeshoptDecoder` ✅ wired |
| KTX2 / Basis textures | `MESH_KTX2_ENABLED=true` (default) | `KTX2Loader` registered in `widgets/viewer-canvas/three/gltf-loader-setup.ts` (drei does NOT auto-register) |
| LOD generation | `MESH_LOD_RATIOS=0.5,0.25` (default) | `features/lod`: coarsest level first, LOD0 warmed and swapped in |

## Toolchain

| Half | Runtime | Pinned where |
| --- | --- | --- |
| Backend | **Go 1.27.4** | `backend/go.work` + all 12 `go.mod` files; `golang:1.27.4-alpine` in every service Dockerfile |
| Frontend | **Node 26 + Yarn 4.18.1** (via corepack), Vite 8.4, React 19.3, TypeScript 7.0.2 | `frontend/package.json` |
| Desktop | **Electron 45.5.0**, electron-builder 26.18.1, TypeScript 7.0.2, Yarn 4.18.1 | `desktop/package.json` |
| Datastores | PostgreSQL 18.7, Redis 8.12.0 | `docker-compose.yml` |

The backend's full pinned-dependency matrix, per-module breakdown, and the
upgrade procedure live in
[`backend/README.md#toolchain--dependencies`](backend/README.md#toolchain--dependencies).
The 2026-11-30 backend refresh updates `go-redis/v9` to **v9.24.1** across
all five modules that require it; Go remains at 1.27.4.

## Development

Frontend and backend run independently.

```bash
# Backend (from backend/)
make compose-up      # docker compose: postgres, redis, prometheus, all services
make build           # binaries to backend/bin/
make test            # go test -race -shuffle=on across all 12 modules
make lint            # golangci-lint across all 12 modules
make check           # fmt + tidy drift + vet + lint + race tests + vulnerability scan

# Frontend (from frontend/)
yarn dev             # :3000, /api proxied to the gateway on :8080
```

> The frontend is **not** a compose service — run it locally. It listens on
> port **3000** (`vite.config.ts`), not Vite's default 5173:
> `PASSKEY_RP_ORIGINS` is pinned to `http://localhost:3000`, and a mismatched
> origin fails every WebAuthn ceremony with an opaque client-side
> `SecurityError` and no server log. `VITE_API_URL` stays empty in dev and in
> production (`.env.development`, `.env.production`): the SPA is single-origin.

Browse `http://localhost:8080/docs` for the Scalar API explorer.

## Architecture rules (repo-wide)

- **Layered, dependencies pointing inward.** The frontend is Feature-Sliced,
  enforced by `src/architecture.spec.ts`; the backend services keep their
  transport, service and storage layers apart.
- **Hard cap: 200 lines per product file**, on both sides, checked by hand
  and in review.
- **No speculative abstractions, no dead code.** Add only what the current
  task requires.
- **Tests**: `testify/suite` + `gotest.tools/v3/assert` on the backend;
  Vitest (`*.spec.ts(x)`, one beside every module) and a React Cosmos fixture
  per rendering slice on the frontend.
- **Cross-service contracts**: protobuf for internal gRPC, OpenAPI 3.2 for
  the gateway; both schemas generate code on each side (`oapi-codegen` for
  Go, `@hey-api/openapi-ts` for the frontend).
