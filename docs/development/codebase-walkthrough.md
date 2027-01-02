# Codebase walkthrough

This page shows the code that exists today. It follows how each program starts and how a request moves through it. For the planned product, see the [product brief](../product/product-brief.md) and the [system overview](../architecture/system-overview.md). For the domain terms, see the [glossary](glossary.md). To run the project on your machine, see [local setup](local-setup.md).

## What exists today and what is planned

| Area | Exists today | Planned |
|---|---|---|
| API (`services/api/`) | Startup, configuration, logging, a database connection pool, `GET /healthz` and `GET /readyz` | Authentication and the `/api/v1/*` business endpoints |
| Worker (`services/worker/`) | Only the start and stop lifecycle. It doesn't process any jobs. | Durable job processing and the [transactional outbox](../decisions/0005-transactional-outbox.md) |
| Migrations (`migrations/`, `services/migrate/`) | A runner that applies ordered SQL files, with `up` and `down` | The domain database schema |
| Web (`apps/web/`) | A landing page and a demo console prototype | Connection to a live API |
| Domain logic | Not built yet | Domain packages and phases 2-7 of the [README roadmap](../../README.md) |

## How the API starts

The entry point is `services/api/main.go`. Its `run()` function does these steps in order:

```text
config.Load -> logging.New -> database.Open -> httpapi.NewServer -> listen and wait
```

1. **Configuration.** [`config.go`](../../internal/platform/config/config.go) defines `Config` and `Load()`. `Load()` reads four environment variables (`ACCORDRAIL_ENV`, `HTTP_ADDR`, `DATABASE_URL` and `LOG_LEVEL`) and rejects bad values before the program starts. `DATABASE_URL` is required and must be a PostgreSQL URL with a host and a user. `LOG_LEVEL` must be `debug`, `info`, `warn` or `error`.
2. **Logging.** [`logging.go`](../../internal/platform/logging/logging.go) has `New(level)`, which returns a logger that writes JSON to standard output. An unknown level becomes info. The checking of the level happens earlier, in `config.Load()`.
3. **Database.** [`postgres.go`](../../internal/platform/database/postgres.go) has `Open()`. It creates a `pgx` connection pool and pings the database. If the ping fails, startup stops with an error.
4. **HTTP server.** [`server.go`](../../internal/platform/httpapi/server.go) has `NewServer()`, which builds the server. Back in `main.go`, the address is set from `HTTP_ADDR` and the server starts listening.
5. **Shutdown.** When the API gets Ctrl+C or `SIGTERM`, it shuts the server down and waits up to 10 seconds.

## How a request is handled

The server has two routes for now:

- `GET /healthz` always replies `200` with `{"status": "ok"}`.
- `GET /readyz` pings the database with a 2-second limit. It replies `200` with `{"status": "ready"}`, or `503` with `{"status": "not_ready"}` if the ping fails.

Both routes sit inside a `requestID` wrapper. If a caller sends a valid `X-Request-ID` header, the server sends the same value back. The value is only for diagnostics and is never used for identity or permissions. Every JSON reply also sets `X-Content-Type-Options: nosniff`.

The tests sit next to the code, for example [`config_test.go`](../../internal/platform/config/config_test.go) and [`server_test.go`](../../internal/platform/httpapi/server_test.go).

## The worker

[`services/worker/main.go`](../../services/worker/main.go) starts the same way as the API: configuration, logging, then the database. It has no HTTP server. Once connected, it logs that no durable processors are configured and waits until it is told to stop. A comment in the file says that no job or outbox schema exists yet.

## Migrations

[`services/migrate/main.go`](../../services/migrate/main.go) is a command-line tool that takes one argument, `up` or `down`. It loads the configuration, opens the database with a 30-second limit, and calls the runner in [`migrate.go`](../../migrations/migrate.go).

- `Up` creates a table called `accordrail_schema_migrations` if it's missing. It keeps track of which migrations were applied. Then it runs every `*.up.sql` file that hasn't been applied yet, in name order, each in its own transaction.
- `Down` takes the most recently applied migration and runs its matching `.down.sql` file. It stops with an error if nothing has been applied, or if the rollback file is missing.

So far there is one migration: [`0001_platform_metadata.up.sql`](../../migrations/0001_platform_metadata.up.