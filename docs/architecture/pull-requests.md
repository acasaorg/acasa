# Pull requests

Status: Partial · Step 1 · Risk: Red · Code: .github/workflows/ci.yml

How a change reaches `main`: its risk level, its checks and who has to look at it. What a pull request contains is in the [contribution guide](https://github.com/acasaorg/.github/blob/main/CONTRIBUTING.md).

Working today: the `Fast`, `Security` and `Docs` checks, race tests, builds for amd64 and arm64, and `CI result`. The rest arrives in step 1.

## Rules

**A workflow sets the risk level from the changed files.** Nobody chooses it, and the highest level wins.

| Level | Files | Before merging |
| --- | --- | --- |
| **Red** | `internal/storage`, `backup`, `accounts`, `updates`; `acasa-hostd`, `acasa-filed`, `acasa-updater`; migrations; installer; `.github`; signing; `docs/architecture`; files that decide how a change is checked, with pinned tools and actions | All checks, full VM tests, and an AI review that takes extra care. A second review by another tool is welcome |
| **Yellow** | API contract, plugin contract, gateway, apps, remote access, dependencies, and everything not named here | All checks and one AI review |
| **Green** | Web screens, interface texts, other docs, tests | All checks and one AI review |

Patch updates were green in the first plan. They are yellow now, because a workflow that looks only at file names can't tell a patch update from a new dependency.

**Order of work:** `P0` first, then red pull requests that block others, then by age. An open pull request is finished before a new one starts, with at most three open agent pull requests.

**Rules that protect the pipeline itself**

- Workflows get read-only rights unless one job needs more. Every action is pinned to a full commit, and Renovate updates the pin.
- Pull requests from forks never see a secret and never run on our own machines.
- A workflow using `pull_request_target` never checks out or runs code from the pull request.
- The definitions of the checks should come from `main`, so a pull request can't switch off its own tests. Today only the review does. The checks run the pull request's own `Makefile`.

## How it works

| Check | Runs on | About |
| --- | --- | --- |
| `Fast` | Every pull request | `make check`, race tests, generated files current |
| `Web` | Every pull request | Playwright, and the limits in [performance.md](performance.md) |
| `VM` | Red and yellow, and the merge queue | Install, update, rollback and storage scenarios on Debian and Ubuntu |
| `Security` | Every pull request, and weekly | Known vulnerabilities, leaked secrets, licence of new dependencies, workflow linting |
| `Docs` | Every pull request | Links work, every doc is in its index, every architecture doc has a status line (`Fast` also checks that every feature folder has a doc via `docs/feature_docs_test.go`) |
| `Contracts` | When the API or `proto/` changes | Nothing removed or renamed without a new version |
| `Review` | Every pull request from our own branches, after `CI` | Sets the size and risk labels, reviews with AI, and merges |
| `CI result` | Every pull request | The only required check. Fails if anything was skipped that should have run |

**Merge queue on `main`:** each change is tested again together with those ahead of it, so `main` always works.

**The AI review merges.** When all checks passed and nothing must be fixed, the pull request merges by itself, also a red one. The owner decided this on 23 December 2026. The label `hold` stops a pull request that somebody wants to read first. How it works, and what it can't protect against, is in [pull request automation](https://github.com/acasaorg/.github/blob/main/docs/pull-request-automation.md).

## When it fails

- **A check fails:** the pull request can't merge once the rules on GitHub are active.
- **A check is skipped that should have run:** `CI result` fails.

## Why this way

Silo is the model, with two deliberate differences. Silo closes pull requests from people who have not had one merged before, or been invited. acasa needs strangers to test and update catalogue apps, so it stays open. Silo has several maintainers, and acasa has one, so its rules must never wait for a second person.

The first plan was that no AI review ever merges, and that a check called `Owner review` holds yellow and red pull requests until the owner adds the label `owner-reviewed`. GitHub doesn't let authors approve their own pull requests, so a rule asking for one approval would lock a single maintainer out. The owner chose speed instead. When a second maintainer joins, add code owner approval.

## Tests

`actionlint` and `zizmor` check the workflows in `make check` and in `Security`. `docs/feature_docs_test.go` checks in `make check` that every doc is listed in `docs/README.md`, every architecture doc has a valid status line, and every folder in `internal/` and `web/src/features/` is covered by an architecture doc.

## Not yet

- `VM`, `Contracts` and the merge queue arrive in step 1. `Review` starts working here when the owner has stored the secret `CLAUDE_CODE_OAUTH_TOKEN`.
- `Security` doesn't check the licence of new dependencies.
- While the repositories are private on GitHub's free plan, rulesets and the merge queue are unavailable. A failed check warns but does not block, and Renovate doesn't merge by itself.
- The race tests and builds run in a job of their own next to `Fast`.
- The workflow file itself comes from the pull request. The shared checks it calls are pinned to a commit of the `.github` repository.
