# One binary and Compose

Status: done, except running containers in a test VM · 24 December 2026 · [Spike 1](https://github.com/acasaorg/acasa/issues/5)

## Problem

Do the chosen backend libraries build into static programs for both processors, and does Compose run a file that acasa resolved itself without changing its meaning?

## What was tried

A throwaway program with Huma 2.41.0, `modernc.org/sqlite` 1.64.0, the Moby client 0.6.4 and `compose-go` 2.17.0. A second one with the Compose Go SDK 5.8.1. Both with Go 1.27.5 and `CGO_ENABLED=0`, on a PC with 16 threads.

## Results

**Static builds work,** for amd64 and arm64. The arm64 programs were built, not started.

| Program | Size (amd64, arm64) | Go modules | Packages |
| --- | --- | --- | --- |
| Our libraries, without the SDK | 13 and 12 MiB | 37 | 344 |
| Only the Compose Go SDK | 28 and 26 MiB | 106 | 848 |

**The database holds.** 8 writers and 32 readers for 5 seconds, with the rules from [database.md](../architecture/database.md): 28,106 writes, 764,064 reads, no error. OFD locking switches on. A read pool opened with `query_only` refuses writes. A `VACUUM INTO` copy passes its integrity check. The files were in memory, so these numbers say nothing about the speed of a disk.

**A resolved file is not safe as `compose-go` writes it.** This is the important result.

`compose-go` replaces `$$` with `$` while it resolves, and writes a single `$` into the result. Compose then reads that `$` as a variable and replaces it **a second time**:

| In the catalogue | Checked by `acasa-hostd` | What Compose would run |
| --- | --- | --- |
| `$${EVIL:-/etc}` | the text `${EVIL:-/etc}` | the value of `EVIL`, or `/etc` |
| `$${POSTGRES_USER:-postgres}` | the text `${POSTGRES_USER:-postgres}` | `postgres`, decided too early |
| `$$$$x` | `$$x` | `$x` |

So "what was checked is exactly what runs" would be false. Three ways were compared by reading the written file again with `compose-go`:

| Way | Same meaning when read again? |
| --- | --- |
| As written | No |
| Double every `$` in the text, as `docker compose config` does | No. Names with a `$`, such as labels, change, because Compose only replaces variables in values |
| Double `$` in values only, never in names | Yes, in both test files |

## Decision

- **Keep the bundled Compose binary.** The SDK builds cleanly, but nearly triples the number of modules, and would run Compose inside the root program.
- `acasa-hostd` doubles `$` in values when it writes the resolved file.
- **It then reads its own file again and compares.** If the meaning differs in any way, nothing runs. That also catches a case nobody thought of, and a future change in `compose-go`.
- Compose gets an empty environment, apart from what it needs itself, so there is nothing to insert.

## Still open

- Run the resolved file with the Compose binary in a test VM.
- Start the arm64 program on an arm64 machine.
- Read `--progress json` from a real download. In the source it is one JSON object per line, with `id`, `parent_id`, `status`, `current`, `total` and `percent`.
