# Testing

Status: Partial · Step 1 · Risk: Yellow · Code: Makefile, test/vm

Which tests exist, where they run and which situations acasa must survive.

Working today: `make check`, `make race`, `make e2e`, and the fake host for setup and admin passwords. There are no VM tests.

## Rules

- A bug fix starts with a test that fails.
- `make check` stays under one minute, and passes before a task is called done.
- Disk-changing code runs only inside test VMs.
- A storage change without a VM test for interruption is not finished.
- Never weaken a safety check to make a test pass.

## How it works

| Level | When | What |
| --- | --- | --- |
| **Fast checks** | Every change, under one minute | `make check`: formatting, linting, `go test ./...`, web tests, and that generated files (`openapi.json`, web client, Protobuf, sqlc) are current |
| **Slower checks** | Every pull request | `go test -race ./...` (needs a C compiler), Playwright, and the limits in [performance.md](performance.md) |
| **VM tests** | Red and yellow pull requests, and the merge queue | Incus VMs with extra virtual disks, on Debian 13 and Ubuntu 24.04 and 26.04 |
| **Real hardware** | Before "Preview" is removed from pools | A mini PC with at least three disks. See [storage.md](storage.md) |

**Fake host.** `acasa-hostd --fake` behaves like a server with example disks and apps. It lets the interface and API be built without root or Docker.

**VM tests** run with `make vm-test T=<name>`, for one scenario at a time.

### Update scenarios that must pass

- Power cut at every step of a self-update and of an app update
- New `acasa-hostd` that exits at once, hangs, or fails after its database migration
- Upload to a name that exists, across subvolumes, and on a full disk

The storage scenarios are in [storage.md](storage.md).

## When it fails

A failing check will block the merge once the rules on GitHub are active. Until then it only warns, and the AI review doesn't merge.

## Why this way

VM tests are slow, so green pull requests don't wait for them. The first plan ran them on every pull request.

VMs can't imitate bad cables, USB adapters or faulty drive firmware, so storage also needs real hardware.

## Tests

This page is about them.

## Not yet

VM tests, `make vm-test`, scrolling 50,000 files (step 2), and example data in the fake host.
