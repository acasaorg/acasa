# Database

Status: Partial · Step 1 · Risk: Red · Code: internal/database

How `acasad` stores its data: two SQLite files on the server, with nothing else to install.

Working today: opening a file safely, updating its tables, and copying it. `acasad` keeps accounts, settings, alerts, apps, jobs and everything else in `acasa.db`, and measurements in `metrics.db`.

## Rules

- Two files: `acasa.db` for everything that must survive, and `metrics.db` for measurements.
- Open two `*sql.DB` pools on startup:
  - a dedicated write pool (`SetMaxOpenConns(1)`), using `BEGIN IMMEDIATE` for write transactions
  - a concurrent read pool (`SetMaxOpenConns(max(4, runtime.NumCPU()))`)
- Every connection sets `journal_mode=WAL`, `busy_timeout=5000` and `foreign_keys=ON`.
- `acasa.db` uses `synchronous=FULL`, because under WAL `NORMAL` can lose the last saved changes in a power cut, and those may be a password or a job. `metrics.db` uses `NORMAL`.
- Enable Linux OFD locking (`OFDLocking()`). Without it, any code in the program that opens and closes the file removes SQLite's locks.
- Only the user `acasa` can read the files.
- A file that disappeared, for example with its disk, is an error. SQLite would start an empty one.
- A damaged `metrics.db`, or one from a newer version, becomes `metrics.db.old`, and a new one starts. Never do this with `acasa.db`.
- Migrations only go forward. Never change one that has been released.
- **All pending migrations run in one transaction.** Either all of them succeed, or the file stays as it was. A migration never contains `COMMIT`, `ROLLBACK` or `BEGIN`. acasa refuses to go on after one, but can't undo it. So a test runs every real migration.
- An older acasa refuses a file that a newer one has changed.
- Queries are SQL files that sqlc turns into typed Go. There is no ORM.
- Copy the database only with `VACUUM INTO`, to a new file name. Never copy the raw file under WAL. SQLite doesn't flush such a copy to the disk, so `Copy` in `internal/database` does.

## How it works

`internal/database` opens the files. Migrations and SQL queries live in `db/`, as plain SQL (`db/migrations` for `acasa.db`, `db/metrics` for `metrics.db`), and sqlc writes the Go code for the queries. Migrations are called `0001_name.sql`, `0002_name.sql` and so on, without a gap, and `PRAGMA user_version` counts how many a file has. After the last one, SQLite checks that every row still points to a row that exists. The driver is `modernc.org/sqlite`: pure Go, so builds are static and cross-compile to arm64.

Copies are made in two places: before a [self-update](self-update.md), and for every [backup](backups.md).

## When it fails

| Failure | What happens |
| --- | --- |
| Power cut | With `synchronous=FULL`, saved changes stay saved |
| A migration fails | Nothing changes, and acasa doesn't start with that file |
| The disk is full when a job ends | The end stays in memory, and is saved before the next job starts or when acasa stops. acasa starts anyway |
| A new version fails after its migration | The updater restores the copy from before the update. There are no backward migrations |

## Why this way

The core must start on a broken system, without Docker or other services. That rules out Postgres. Split pools and WAL handle single-server concurrency cleanly. Confidence is very high. Reconsider it only if acasa ever manages many servers at once.

`modernc.org/sqlite` needs no C compiler, unlike drivers that wrap the C library.

**Our own 100 lines instead of goose,** which was the first choice. goose finishes each migration separately, so a failure in the third would leave the first two. It also names the drivers of eight other databases as its dependencies. SQLite can change tables inside a transaction, so little code is needed.

## Tests

- The tests in `internal/database` cover many readers and writers, a full disk, a failed migration, a newer file, and a copy while acasa runs.
- [Spike 1](../design/2026-12-24-one-binary-and-compose.md) built the driver into static programs for amd64 and arm64.
- The update scenarios in [testing.md](testing.md) include a failure after a database migration.

## Not yet

- A test that cuts the power while `acasad` writes. The tests of installing, updating and backups already do so in virtual machines.
