# Docs

For people and agents who change the code. Guides for people who *use* acasa will be in `acasa-website`.

Every architecture doc starts with a status line:

| Status | Meaning |
| --- | --- |
| `Planned` | Decided, not built. Don't assume that any code exists |
| `Partial` | Some of it works. The doc says exactly which parts |
| `Shipped` | Describes the current code, with real file paths |

## Scope and plans

| Doc | What it covers |
| --- | --- |
| [Version 1 scope](architecture/v1-scope.md) | What acasa is for, the decisions, what waits, and the open risks |
| [Build order](architecture/build-order.md) | The steps, the six spikes, and when each one is done |
| [Non-goals](non-goals.md) | What acasa will never do, and why |
| [Held back](held-back.md) | Versions that are not the latest, and why |

## Server

| Doc | What it covers |
| --- | --- |
| [Root boundary](architecture/root-boundary.md) | What keeps the network-facing part away from root |
| [Storage](architecture/storage.md) | Disks, pools, and why every change is a plan first |

## Web interface

| Doc | What it covers |
| --- | --- |
| [Design system](architecture/design-system.md) | The idea behind every screen, and the rules that follow from it |
| [Performance](architecture/performance.md) | Speed limits and how to stay inside them |

## Working on acasa

| Doc | What it covers |
| --- | --- |
| [Pull requests](architecture/pull-requests.md) | Risk levels, checks and who reviews what |

The docs for the other subsystems are being written.
