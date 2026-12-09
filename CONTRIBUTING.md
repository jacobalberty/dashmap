# Contributing

## Setup

You need Go (the version in `go.mod`), Node (the version in `.nvmrc`), Docker, and
[buf](https://buf.build/docs/installation) if you change `proto/`.

```sh
cp .env.example .env      # DATABASE_URL already points at the compose Postgres
make db                   # Postgres in Docker, bound to localhost
make run-api              # API on :8080 (no embedded SPA)
make web-dev              # Vue dev server with hot reload, proxying /api to :8080
make run-worker           # ingest worker; set VIDEO_ROOT to some footage first
```

`make help` lists every target.

## Before you push

```sh
make check
```

This runs what CI runs, with the same tool versions (pinned in
`.github/tool-versions.env`):
- **Go:** gofmt, `go vet`, `go fix`, golangci-lint, the race-enabled unit and integration
  tests, and govulncheck.
- **Web:** typecheck, eslint, the prettier check, vitest, and the production build.

The integration tests need `DATABASE_URL`, so run `make db` first. To run just the
integration tests in a throwaway container, use `make test-integration`.

CI also runs gitleaks, buf lint and generate, CodeQL, and a Docker build. These have no
make targets.

## Where things are

| Path | What |
|---|---|
| `cmd/dashmap` | Entry point: one file per subcommand (`serve`, `worker`, `migrate`), plus `healthcheck` |
| `internal/api` | HTTP handlers, middleware, routing |
| `internal/query` | Read-side SQL for the API |
| `internal/ingest` | The worker: watch, scan, plan and process clips, prune. `ingest.go` maps the files |
| `internal/sei` | MP4/SEI telemetry parser; `seitest` builds test MP4s |
| `internal/media` | Serving files from `VIDEO_ROOT` (confined with `os.Root`) and zip downloads |
| `internal/db` | Connection and goose migrations (`migrations/`) |
| `internal/web` | The Vue SPA and the Go code that embeds it |

## Conventions

- **Commits:** use [conventional commits](https://www.conventionalcommits.org/) (`fix(ingest): ...`,
  `feat(api): ...`). The release changelog and version bump are computed from them.
- **Tests:** a bug fix comes with a test that fails without it.
  - Go integration tests use the `integration` build tag and the shared helpers in
    `internal/ingest/helpers_integration_test.go`.
  - Web logic lives in `lib/` or `composables/`, so vitest can test it without mounting
    components.
- **Migrations:** add a new file under `internal/db/migrations`. Never edit one that has
  shipped.
- **Untrusted input:** footage files and `event.json` come from a USB drive. Treat their
  contents as untrusted:
  - bound sizes read from files;
  - never build HTML from their strings.
