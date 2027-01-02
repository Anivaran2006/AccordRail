# Database and migrations

PostgreSQL is the transactional store. Set `DATABASE_URL` in the process environment. Local Compose uses `accordrail` as the database/user and `accordrail-local-only` as the local password, matching `.env.example`.

Add ordered `<sequence>_<description>.up.sql` and matching `.down.sql` files in `migrations/`. Keep migrations narrowly scoped, review existing-data impact, and prefer forward-compatible changes. The embedded runner applies each up file transactionally and records its filename and SHA-256 checksum (computed over LF-normalized UTF-8 bytes) in `accordrail_schema_migrations`. A down command reverses only the latest applied file; it must not be used as an assumed production recovery strategy.

## Checksum verification and CLI commands

Do not modify a `.up.sql` file after it has been applied to an environment. Before applying new migrations, `up` verifies every already-applied migration against the embedded files and aborts immediately if any version has drifted or is missing from the binary.

Available subcommands via `go run ./services/migrate` (or `bin/accordrail-migrate`):

- `up` / `make migrate-up`: ensure the ledger schema includes `checksum`, verify applied checksums, and apply pending migrations atomically.
- `down` / `make migrate-down`: roll back only the latest applied migration.
- `status [--json]` / `make migrate-status`: strictly read-only inspection reporting each migration as `applied`, `pending`, `drifted`, `missing_embedded`, or `unrecorded_checksum`.
- `verify [--require-latest]` / `make migrate-verify`: strictly read-only check that exits non-zero on drift, missing embedded files, or (with `--require-latest`) pending migrations.
- `backfill-checksums` / `make migrate-backfill-checksums`: explicitly populate `NULL` checksums for legacy ledger rows created before checksum tracking was added.

Pre-existing rows with `checksum IS NULL` are surfaced as `unrecorded_checksum` without blocking `up` or `verify`. Run `backfill-checksums` explicitly when upgrading an existing database.

The initial migration is a foundation marker only. Add real schema alongside domain operations, ownership rules, foreign keys, uniqueness, indexes, and integration tests. Production migration rollout needs backups and an explicit operational plan.
