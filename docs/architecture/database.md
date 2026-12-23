# Database

Status: Planned · Step 1 · Risk: Red · Code: db, internal

How `acasad` stores its data: two SQLite files on the server, with nothing else to install.

## Rules

- Two files: `acasa.db` for everything that must survive, and `metrics.db` for measurements.
- Open two `*sql.DB` pools on startup:
  - a dedicated write pool (`SetMaxOpenConns(1)`), using `BEGIN IMMEDIATE` for write transactions
  - a concurrent read pool (`SetMaxOpenConns(max(4, runtime.NumCPU()))`)
- Every connection sets `journal_mode=WAL`, `busy_timeout=5000` and `foreign_keys=ON`.
- `acasa.db` uses `synchronous=FULL`, because under WAL `NORMAL` can lose the last saved changes in a power cut, and those may be a password or a job. `metrics.db` uses `NORMAL`.
- Enable Linux OFD locking (`OFDLocking()`).
- Migrations only go forward. Never change one that has been released.
- Queries are SQL files that sqlc turns into typed Go. There is no ORM.
- Copy the database only with `VACUUM INTO`, to a new file name. Never copy the raw file under WAL.

## How it works

Migrations (goose) and SQL queries (sqlc) will live in `db/`. The driver is `modernc.org/sqlite`: pure Go, so builds are static and cross-compile to arm64.

Copies are made in two places: before a [self-update](self-update.md), and for every [backup](backups.md).

## When it fails

| Failure | What happens |
| --- | --- |
| Power cut | With `synchronous=FULL`, saved changes stay saved |
| A migration fails during an update | The updater restores the copy from before the update. There are no backward migrations |

## Why this way

The core must start on a broken system, without Docker or other services. That rules out Postgres. Split pools and WAL handle single-server concurrency cleanly. Confidence is very high. Reconsider it only if acasa ever manages many servers at once.

`modernc.org/sqlite` needs no C compiler, unlike drivers that wrap the C library.

## Tests

- Spike 1 builds the driver with split pools, WAL and OFD locking into static amd64 and arm64 programs.
- The update scenarios in [testing.md](testing.md) include a failure after a database migration.

## Not yet

Everything. acasa stores nothing today.
