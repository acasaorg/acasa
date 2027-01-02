# Testing

Status: Partial · Step 1 · Risk: Yellow · Code: Makefile, test/vm

Which tests exist, where they run and which situations acasa must survive.

Working today: `make check`, `make race`, `make e2e`, and the fake host for setup and admin passwords. `make vm-test` installs, updates and removes acasa on Debian 13, also with broken versions and power cuts, looks at extra disks, tries the file worker with two Linux users, checks the gateway, reads the timeline, and makes backups on a second disk.

## Rules

- A bug fix starts with a test that fails.
- `make check` stays under one minute, and passes before a task is called done.
- Disk-changing code runs only inside test VMs.
- A storage change without a VM test for interruption is not finished.
- Never weaken a safety check to make a test pass.
- **Before adding a test, name the bug it would catch.** If you can't, or another check already catches it, don't add it.

## How it works

**What gets a test:** rights and secrets, anything that can lose data, the API and plugin contracts, failures such as a power cut or a retry, and logic with real edge cases.

**What doesn't:** layout and wording, code that only passes values on, and the behaviour of a library. Agents like to test the same thing in every layer. Test it once, where it is decided, and once more where the parts are joined.

| Level | When | What |
| --- | --- | --- |
| **While working** | As often as you like | `make check-changed`: only the checks that your changes can affect |
| **Fast checks** | Every change, under one minute | `make check`: formatting, linting, `go test ./...`, web tests, and that generated files (`openapi.json`, web client, Protobuf, sqlc) are current |
| **Slower checks** | Every pull request | `make verify`: `go test -race ./...` (needs a C compiler), Playwright, and the limits in [performance.md](performance.md) |
| **VM tests** | Pull requests that change files about the system, also through `make verify` | QEMU virtual machines with extra virtual disks, on Debian 13. Before a release also on Ubuntu 26.04 |
| **Real hardware** | Before "Preview" is removed from multi-disk pools | A mini PC with at least three disks. See [storage.md](storage.md) |

**`make check-changed`** compares your files with the last common commit of your branch and `origin/main`, also those that aren't committed yet. For Go it takes the changed packages and every package that needs them. When it doesn't know a file, or the file decides how things are checked, it runs all of `make check`. It prints what it runs and what it skips. It never replaces `make check` before a push. The rules are in `tools/check-changed.py`.

**Fake host.** `acasa-hostd --fake` behaves like a server with example disks and apps. It lets the interface and API be built without root or Docker. `acasad` reads the disks itself, so it has a `--fake` too, which shows example disks.

**VM tests** are Go tests in `test/vm`. `make vm-test T=<name> VM=debian-13` runs one scenario on one system.

- **They run on Debian 13 alone,** decided by the owner on 2 January 2027, because a later ISO will most likely be built on it. Ubuntu 26.04 stays supported and is tested before each release, with `make vm-test VM='$(SUPPORTED)'`.
- They start QEMU as a normal user. They need `qemu-system-x86_64`, `/dev/kvm`, and once about 1.2 GB of system images.
- acasa isn't supported on the systems in `OTHERS` of the `Makefile`, but it installs there. `make vm-test T='TestScript|TestUpdate$$' VM='$(OTHERS)'` shows whether it still does. It downloads another 3.4 GB, and `make verify` doesn't run it.
- Every image and its checksum is pinned in `systems.json`, and checked before every test. A test never changes the image, so each one starts with a fresh system.
- `powerCut` stops the machine at once, like pulling the plug. What the system had not written to its disk is lost. What it had written without a flush is not lost, unlike with a real disk, so a missing flush can go unnoticed.
- `internal/channel/testsite` signs with the test key and plays the website, inside the machine. It can stop a download in the middle.
- When a test fails, the text from the machine's screen is in `.dev/vm`.

### Update scenarios that must pass

- Power cut at every step of a self-update and of an app update
- New `acasa-hostd` that exits at once, hangs, or fails after its database migration
- Upload to a name that exists, across subvolumes, and on a full disk

The storage scenarios are in [storage.md](storage.md).

## When it fails

`tools/pull-request.sh` refuses to merge. See [pull-requests.md](pull-requests.md).

## Why this way

VM tests are slow, so green pull requests don't wait for them. The first plan ran them on every pull request.

**QEMU and not Incus.** The first plan used Incus. It needs a service with root rights and a user in its group, on every PC. A test needs only a machine that starts, stops and loses its power, and QEMU does that alone.

VMs can't imitate bad cables, USB adapters or faulty drive firmware, so storage also needs real hardware.

## Tests

This page is about them.

## Not yet

VM scenarios for app updates and for changing disks, the speed of a large folder, and example data in the fake host.
