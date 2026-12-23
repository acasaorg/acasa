# One binary and Compose

Status: done · 24 December 2026 · [Spike 1](https://github.com/acasaorg/acasa/issues/5)

## Problem

Do the chosen backend libraries build into static programs for both processors, and does Compose run a file that acasa resolved itself without changing its meaning?

## What was tried

A throwaway program with Huma 2.41.0, `modernc.org/sqlite` 1.64.0, the Moby client 0.6.4 and `compose-go` 2.17.0. A second one with the Compose Go SDK 5.8.1. Both with Go 1.27.5 and `CGO_ENABLED=0`, on a PC with 16 threads. Then the checked file was run with Compose 5.8.1 on throwaway GitHub machines, one amd64 and one arm64. The code is on the branch `spike/compose`, which is never merged.

## Results

**Static builds work,** for amd64 and arm64. The big test program was built for arm64, not started. A smaller static one, which checks a Compose file, ran on both processors.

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

**The third way holds in a real container.** With the checked file, a container saw exactly the values that were checked. With the file as `compose-go` writes it, the same container got `B=taken-from-the-environment`.

**Comparing isn't enough, because a file can point outside itself.** An independent review found this. The first and the last row were seen on GitHub's machines, `env_file` and `label_file` in a local test. Configs and secrets were not tested:

| In the file | What happens |
| --- | --- |
| `environment: [EVIL]`, without a value | Compose fills it in later, from a `.env` file in the folder or from its own environment |
| `env_file`, `label_file`, configs and secrets from a file | The content can change after the check |
| `provider: {type: evil}` | **Compose starts the program `evil` on the host.** Run by root, it ran as root |

The last one is in no list of dangerous fields that we had written. A list of what is forbidden will always miss something, and every new Compose version can add a field.

## Decision

- **Keep the bundled Compose binary.** The SDK builds cleanly, but nearly triples the number of modules, and would run Compose inside the root program.
- `acasa-hostd` doubles `$` in values when it writes the resolved file.
- **It then reads its own file again and compares.** If the meaning differs in any way, nothing runs. That also catches a future change in `compose-go`.
- **Only fields on a fixed list are accepted.** Everything else is refused, both in the original and in the resolved file. A new field needs a pull request, like any change to the root boundary.
- `privileged` and `network_mode` need an exception in the signed `app.yaml`.
- **The file must stand on its own.** Refused: a second YAML document in the same file, because `compose-go` merges it in, a variable without a value, a setting that the app doesn't declare, `env_file`, `label_file`, `extends`, `include`, and configs or secrets.
- Compose gets an empty environment, apart from what it needs itself, `--env-file /dev/null` because it reads `.env` by itself, and an explicit `-f`, in a folder that only root can write.
- The list says which fields may appear. Their values need checks of their own. The test program accepted `/:/host`, the Docker socket and a volume of another app. An app could also replace one of its own folders with a link to `/etc` after the check.

## Still open

- Which values are allowed for each field on the list, and how a mounted folder is held in place against links. That belongs to step 3, before the first app is installed.

## For the progress display

`--progress json` writes one object per line to standard error, while pulling and while starting. A layer has `parent_id`, `current`, `total` and `percent`. The image itself has no total, so acasa adds up its layers. `up --wait` ends with `"text":"Healthy"`.
