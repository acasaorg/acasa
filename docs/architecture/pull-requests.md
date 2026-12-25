# Pull requests

Status: Partial · Step 1 · Risk: Red · Code: Makefile

How a change reaches `main`: its risk level, its checks and who has to look at it. What a pull request contains is in the [contribution guide](https://github.com/acasaorg/.github/blob/main/CONTRIBUTING.md).

Working today: all of it, except the checks under [Not yet](#not-yet).

## Rules

**Everything runs on the owner's own computer.** No check, review, virtual machine, build or release may rely on GitHub Actions or its minutes, and no repository has a workflow. The owner decided this on 24 December 2026.

**A script sets the risk level from the changed files.** Nobody chooses it, and the highest level wins.

| Level | Files | Before merging |
| --- | --- | --- |
| **Red** | `internal/storage`, `backup`, `accounts`, `updates`; `acasa-hostd`, `acasa-filed`, `acasa-updater`; migrations; installer; signing; `docs/architecture`; files that decide how a change is checked, with pinned tools | All checks, and an AI review that takes extra care. A second review by another tool is welcome |
| **Yellow** | API contract, plugin contract, gateway, apps, remote access, dependencies, and everything not named here | All checks and one AI review |
| **Green** | Web screens, interface texts, other docs, tests | All checks and one AI review |

Patch updates were green in the first plan. They are yellow now, because a script that looks only at file names can't tell a patch update from a new dependency.

**Order of work:** `P0` first, then red pull requests that block others, then by age. An open pull request is finished before a new one starts, with at most three open agent pull requests.

**Code from a fork** never runs directly on the owner's computer. The script refuses it. It belongs in a virtual machine, after the owner read it.

## How it works

| Step | Command | About |
| --- | --- | --- |
| Before opening it | `../.github/tools/checks.sh` | `make verify`, known vulnerabilities, and that every doc is listed and has a status line |
| Check | `tools/pull-request.sh check acasa <number>` | Labels, and the same checks on the change merged with the newest `main` |
| Review | `tools/pull-request.sh review acasa <number> <commit> approved <file>` | Posts the review of an AI run that did not write the change |
| Merge | `tools/pull-request.sh merge acasa <number>` | Only the commit that passed both, and only while `main` is still the one it was tested with |

The script is in the `.github` repository, next to this one, and is run from its `main`. How it works, and what it can't protect against, is in [pull request automation](https://github.com/acasaorg/.github/blob/main/docs/pull-request-automation.md).

`make verify` is `make check`, the race tests, the browser tests with the limits in [performance.md](performance.md), and a build for arm64. When files about the system changed, the [virtual machine tests](testing.md) run too, on Debian and both Ubuntus at the same time. A pull request can change that list, so its reviewer looks at it.

**The AI review merges,** also a red pull request. The owner decided this on 23 December 2026. The label `hold` stops a pull request that somebody wants to read first.

**Commit messages** are written by the script, from the title, the problem and the approach. They never have a link to a chat with an AI. GitHub's own merge button would copy the whole description, so it isn't used.

## When it fails

- **A check fails, or a review asks for changes:** the script refuses to merge.
- **Another pull request was merged first:** the checks run again. So `main` always works, without a merge queue.
- **The owner's computer is off:** nothing is checked or merged. Nothing is lost.

## Why this way

The first plan used GitHub Actions. In December 2026 its free minutes for private repositories ran out within two days, and nothing could be merged. Our own computer costs nothing, and starts virtual machines faster. The price is that GitHub no longer enforces anything: the script does, and whoever has write access could go around it.

Silo is the model for the rest, with two deliberate differences. Silo closes pull requests from people who have not had one merged before, or been invited. acasa needs strangers to test and update catalogue apps, so it stays open. Silo has several maintainers, and acasa has one, so its rules must never wait for a second person.

The first plan was also that no AI review ever merges, and that a check called `Owner review` holds yellow and red pull requests until the owner adds the label `owner-reviewed`. The owner chose speed instead. When a second maintainer joins, add code owner approval.

## Tests

None of its own. Every pull request goes through it.

## Not yet

- `make check` runs `check-licenses` (`tools/check-licenses`) to verify Go and web dependency licenses and ensure no AGPL/GPL code enters Apache-2.0 paths (`sdk/`, `api/openapi.json`, `design/tokens.json`).
- A check that nothing in the API or `proto/` was removed or renamed without a new version.
- A check that every feature folder has a doc.
- A way to test code from forks in a virtual machine.
- Renovate doesn't merge by itself.
