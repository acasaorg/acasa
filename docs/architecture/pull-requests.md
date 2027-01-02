# Pull requests

Status: Partial · Step 1 · Risk: Red · Code: Makefile

How a change reaches `main`: its risk level, its checks and who has to look at it. What a pull request contains is in the [contribution guide](https://github.com/acasaorg/.github/blob/main/CONTRIBUTING.md).

Working today: all of it, except the checks under [Not yet](#not-yet).

## Rules

**Everything runs on the owner's own computer.** No check, review, virtual machine, build or release may rely on GitHub Actions or its minutes, and no repository has a workflow. The owner decided this on 24 December 2026.

**Direct commits on `main` for the owner and local agents.** The owner decided on 25 December 2026 to push small, bite-sized, traceable, human-readable commits directly to `main` (always rebasing onto `origin/main` first) instead of burning tokens on PR ceremony and landing multi-thousand-line squashed commits. Pull requests and full PR auditing stay for external contributors, and even pull requests must keep small, readable commits.

**Risk levels set how much checking and review a change needs.** For external pull requests a script sets the level from the changed files; nobody chooses it, and the highest level wins.

| Level | Files | Before pushing / merging |
| --- | --- | --- |
| **Red** | `internal/storage`, `backup`, `accounts`, `updates`; `acasa-hostd`, `acasa-filed`, `acasa-updater`; migrations; installer; `internal/channel`, `internal/lists` and `internal/publish`; `docs/architecture`; files that decide how a change is checked, with pinned tools | `make check`, `../.github/tools/checks.sh` (includes `make verify` and VM tests when system files change), and an independent AI review that takes extra care |
| **Yellow** | API contract, plugin contract, gateway, apps, remote access, dependencies, and everything not named here | `make check` and the fitting slower check (`make race`, `make e2e` or `make vm-test`); external PRs also require `../.github/tools/checks.sh` and one AI review |
| **Green** | Web screens, interface texts, other docs, tests | `make check` (plus `make e2e` for UI behaviour changes); external PRs also require `../.github/tools/checks.sh` and one AI review |

Patch updates were green in the first plan. They are yellow now, because a script that looks only at file names can't tell a patch update from a new dependency.

**Order of work:** `P0` first, then red changes that block others, then by age. Keep commits small and single-purpose so rebasing onto `origin/main` rarely conflicts and `git log` stays easy for a human to follow.

**Code from a fork** never runs directly on the owner's computer. The script refuses it. It belongs in a virtual machine, after the owner read it.

## How it works

### Direct commits on `main` (owner and local agents)

1. Work in a dedicated git worktree so concurrent agents do not touch the same files.
2. Make small, focused commits with clear messages (no links to AI chats) and matching doc updates.
3. Run `make check-changed` while working and `make check` once before the push. For Red changes, also run `../.github/tools/checks.sh` and get an independent review by a fresh AI run. For other Go, UI or system changes, run the fitting `make race`, `make e2e` or `make vm-test`.
4. Run `git fetch origin && git rebase origin/main` and push directly to `origin/main`.

### External contributor pull requests

| Step | Command | About |
| --- | --- | --- |
| Before opening it | `../.github/tools/checks.sh` | `make verify`, known vulnerabilities, and that every doc is listed, has a status line, and covers every feature folder (`docs/feature_docs_test.go`) |
| Check | `tools/pull-request.sh check acasa <number>` | Labels, and the same checks on the change merged with the newest `main` |
| Review | `tools/pull-request.sh review acasa <number> <commit> approved <file>` | Posts the review of an AI run that did not write the change |
| Merge | `tools/pull-request.sh merge acasa <number>` | Only the commit that passed both, and only while `main` is still the one it was tested with |

The script is in the `.github` repository, next to this one, and is run from its `main`. How it works, and what it can't protect against, is in [pull request automation](https://github.com/acasaorg/.github/blob/main/docs/pull-request-automation.md).

`make verify` is `make check` (including `check-licenses` in `tools/check-licenses`, which checks the licences of Go and web dependencies), `make check-contracts` (OpenAPI and Protobuf backwards compatibility), the race tests, the browser tests with the limits in [performance.md](performance.md), and a build for arm64. When files about the system changed, the [virtual machine tests](testing.md) run too, on Debian and Ubuntu at the same time.

**External pull request merges** happen only after `tools/pull-request.sh` checks and an independent AI review pass. The label `hold` stops a pull request that the owner wants to read first.

**Commit messages** never contain a link to a chat with an AI, whether pushed directly to `main` or merged from a pull request.

### The stop before a push

`tools/git-hooks/pre-push` looks at the commits that no remote has yet, as far as the last `git fetch` knows, and refuses the push when one of them

- has a link to an AI chat in its message, or
- adds more than 1,000 lines by hand. Generated files, lockfiles, moves and deletions don't count.

`make hooks` sets it up once for a clone and all its worktrees, and again after the hook changed. It replaces no other hook. It works for every tool, because git itself starts it.

**Only the owner may allow a larger commit,** for example for recorded test data. The message then says why in a line of its own: `Large-commit: <reason>`. An agent never adds this line, and never pushes with `--no-verify`, without being told to.

## When it fails

- **A check fails, or a review asks for changes:** the script refuses to merge.
- **Another pull request was merged first:** the checks run again. So `main` always works, without a merge queue.
- **The stop before a push refuses a commit:** it names the commit, the reason and how to split it. Nothing was pushed.
- **The owner's computer is off:** nothing is checked or merged. Nothing is lost.

## Why this way

The first plan used GitHub Actions. In December 2026 its free minutes for private repositories ran out within two days, and nothing could be merged. Our own computer costs nothing, and starts virtual machines faster.

The second plan routed every solo-owner and agent change through pull requests and squashed merges. That burned too many tokens on PR verification, produced multi-thousand-line commits on `main`, and created rebase conflicts between parallel agents. Because acasa has a single owner, direct small commits on `main` (always rebased onto `origin/main` first) keep history readable and fast to iterate, while preserving pull requests and strict PR auditing for external contributors. When a second maintainer joins, add code owner approval.

## Tests

`make check` runs `tools/git-hooks/pre-push --test`, which pushes between real temporary repositories.

`docs/feature_docs_test.go` checks in `make check` that every doc is listed in `docs/README.md`, every architecture doc has a valid status line, and every folder in `internal/` and `web/src/features/` is covered by an architecture doc.

## Not yet

- The stop before a push works only in a clone where `make hooks` ran. It doesn't see a commit that GitHub makes itself, the message of a tag, or changes that somebody hides in a merge of more than two branches.
- A way to test code from forks in a virtual machine.
- Renovate doesn't merge by itself.
