# Database

> **Read before touching** `internal/db/client.go`, `internal/db/router.go`, `ent/schema/`, `ent/migrate/`, `internal/db/migrations/`, `internal/dbbackup/`, the `/api/v1/backups` handlers, `streamline backup`/`restore`.
>
> **Covers**: the two connection pools and the boot prewarm, how migrations are generated and checked, the snapshots, their retention, the restore and the Backups page.
>
> **Load-bearing**: a write never goes to the read pool; nothing reads outside its own transaction while it is open; a pending migration is preceded by a snapshot, and a failed one fails the boot.

## Connections

`db.Open` returns one ent client over **two pools** (`internal/db/router.go`): a single connection for every write and every transaction, and four `query_only` connections for autocommit statements starting with `SELECT` (`isRead`), all kept idle-open (`database/sql` closes all but two by default, and a reopened reader starts with an empty page cache and re-reads the schema).
The split is by statement, not by method, because ent sends `INSERT … RETURNING` through `Query`; a write that reaches the read pool fails on `query_only`.
A read never queues behind a write: on the homelab's Ceph volume a write waits on three replicas 25–30 ms apart and some take seconds, which with one shared connection made every page wait behind them.
WAL keeps the readers consistent (each sees what was committed before it started), and nothing reads outside its own transaction while it is open — on one connection that deadlocked, which is why the `withTx` rule exists.
Both pools are named on their spans and connection metrics (`db.client.connection.pool.name` `write|read`).
Each connection has its own page cache, so `readConns` multiplies `cache_size`.
Before `db.Open`, boot reads the database file, its WAL and the builtin engine's bolt piece completion (`bittorrent.PieceCompletionPath`) into the OS page cache (`prewarm` in `internal/server`, eight ranges at once, at most 2 minutes in all): boot queries read rows spread across the database, and re-adding torrents reads the bolt file for every piece.
On network storage each cold page read is a round trip (about 26 ms on a Ceph RBD volume reached over a WAN, up to 200 ms on CephFS, where every random read pulls a readahead window), minutes in all, while large reads pay one round trip per window.

## Migrations and schema

- **Let the generator write a migration whenever it can, and hand-write only what it cannot.**
  A schema change ent can diff is `task migrate:diff`, its output kept as generated, the down step included.
  A migration the diff cannot carry — moving rows between columns or tables (`20260824081500`'s `movie_events` copy), a backfill, a down that folds data back — is written by hand, in the generated file or one of its own, with `atlas.sum` rehashed after.
  `ent/migrate/main.go` runs every new down file on the replayed history and checks it restores the previous schema.
  Atlas's own reverse of a SQLite table rebuild (any change `ALTER TABLE` cannot express — an added column that carries an index included) is just `DROP TABLE new_<table>`, a table that no longer exists on the way down; when the check fails the generator replaces the down with Atlas's plan from the new schema back to the old one, checks that too, and says so in its output.
  `task migrate:check` runs the same check over the whole history (it regenerated ten downs that could never run, the init one included) and keeps every down that passes — which is why `replace_mode`'s hand-written down stays: it folds `replace_mode = 'all'` back into `replace_existing`, data a schema-only plan cannot carry.
  The `down migrations` spec in `internal/db/migrations_test.go` rolls a populated database all the way back through the real runner, so a down that cannot run fails CI.
- **A removed ent schema's table is dropped by the same generator.**
  ent's plan keeps table creations and modifications only, so `ent/migrate/main.go` (`dropUnknownTables`) appends the drop of every table the replayed history holds and `migrate.Tables` no longer declares to the new up file, before the down check.
  It runs only when the diff wrote a file: removing a schema nothing else references needs another schema change in the same diff.
- Prefer the narrowest integer type on ent schema fields (`field.Uint8` for bounded counters like `grab_failures`, `field.Uint16` for small ranges like `number`/`year`) — sqlite storage is identical but Go structs stay memory-efficient.

## Backups

`internal/dbbackup` owns every copy of the database: `VACUUM INTO` snapshots in `<data_dir>/backups` (dir `0700`, files `0600` — they hold password, API-key and session hashes), named `streamline-<kind>-<schema version>-<UTC time>.db` so a listing and the retention pass read nothing but the directory.
It never imports `config` or `db` (the migration runner calls it from inside `db.Open`).
Four kinds, retention per kind (`backup.retention.{scheduled,pre_migration,manual}`, 0 keeps all; `pre-restore` is never pruned).
**`runMigrations` snapshots before applying anything** — only when a migration is pending on a versioned, clean database — and a failed snapshot fails the boot with nothing migrated (`backup.pre_migration: false` opts out); with automated image updates nobody else is there to take the copy.
A snapshot is written under a hidden `.partial` name and renamed once synced.
The `database-backup` job (`24h`) snapshots through its **own connection** (`SnapshotFile`), never the server's own pools, and an automatic run skips when a scheduled backup from within 90% of the job's *current* interval exists, or every restart would rotate the week out.
`streamline backup` never goes through `db.Open` (which would migrate); `streamline restore` validates first (opens, `quick_check`, clean `schema_migrations`, version ≤ `db.LatestSchemaVersion()`), detects a running server by switching the live database out of WAL (SQLite refuses while another connection is open — `ErrInUse`), keeps the replaced file as `pre-restore`, and needs `--force` where no database exists.
**A snapshot that does not finish removes its partial file and SQLite's `-journal`**, and `cmd/main.go` calls `dbbackup.Wait` before anything else at shutdown, or the process exits first and leaves them; what a kill leaves is cleared by the next snapshot or prune once a day old.
The partial file is also the claim on the name (`reserve`), so two processes snapshotting in one second get two files.

**Settings → Backups** (`/api/v1/backups`, admin session only: no API key, whatever its scope, since a backup holds every hash and the indexers' login cookies) lists, makes, downloads and deletes them; it writes no config, so a read-only instance has all of it.
A manual backup runs in `internal/dbbackup/runner`, which is not in `dbbackup` because `internal/db` imports that and `observability` imports `internal/db` through `auth`: one at a time (`409 backup_running`), detached from its request, cancelled with the server, the last run kept in memory.
It compares the free space with the copy's estimated size **plus 100 MiB** first, because the live database is usually on the same disk, and `needed_bytes` is that very sum.
A download name must be one `List` returns (`Find` refuses a link), the file is served through `http.ServeContent` for ranges, and each download and deletion is an INFO line with `backup.name`.
Extensions' snapshots are not in the list.
User docs: "Backups" in `docs/wiki/GitOps-and-Kubernetes.md`.
