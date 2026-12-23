# Pull requests

Status: Partial · Step 1 · Risk: Red · Code: .github/workflows/ci.yml

How a change reaches `main`: its risk level, its checks and who has to look at it. What a pull request contains is in the [contribution guide](https://github.com/acasaorg/.github/blob/main/CONTRIBUTING.md).

Working today: the `Fast`, `Security` and `Docs` checks, race tests, builds for amd64 and arm64, and `CI result`. The rest arrives in step 1.

## Rules

**A workflow sets the risk level from the changed files.** Nobody chooses it, and the highest level wins.

| Level | Files | Before merging |
| --- | --- | --- |
| **Red** | `internal/storage`, `backup`, `accounts`, `updates`; `acasa-hostd`, `acasa-filed`, `acasa-updater`; migrations; installer; `.github`; signing | All checks, full VM tests, review by the *other* AI tool, and the owner reads every line |
| **Yellow** | API contract, plugin contract, gateway, apps, remote access, new dependencies | All checks, one AI review, the owner reads the description and main files |
| **Green** | Web screens, interface texts, docs, tests, patch updates | All checks and one AI review without open findings, then it merges by itself |

**Order of work:** `P0` first, then red pull requests that block others, then by age. An open pull request is finished before a new one starts, with at most three open agent pull requests.

**Rules that protect the pipeline itself**

- Workflows get read-only rights unless one job needs more. Every action is pinned to a full commit, and Renovate updates the pin.
- Pull requests from forks never see a secret and never run on our own machines.
- A workflow using `pull_request_target` never checks out or runs code from the pull request.
- The definitions of the checks come from `main`, so a pull request can't switch off its own tests.

## How it works

| Check | Runs on | About |
| --- | --- | --- |
| `Fast` | Every pull request | `make check`, race tests, generated files current |
| `Web` | When `web/` or the API changes | Playwright, and the limits in [performance.md](performance.md) |
| `VM` | Red and yellow, and the merge queue | Install, update, rollback and storage scenarios on Debian and Ubuntu |
| `Security` | Every pull request, and weekly | Known vulnerabilities, leaked secrets, licence of new dependencies, workflow linting |
| `Docs` | Every pull request | Links work, every doc is in its index, every feature folder has a doc with a status line |
| `Contracts` | When the API or `proto/` changes | Nothing removed or renamed without a new version |
| `Risk`, `Owner review` | Every pull request | The risk level, and the owner's approval |
| `CI result` | Every pull request | The only required check besides `Owner review`. Fails if anything was skipped that should have run |

**Merge queue on `main`:** each change is tested again together with those ahead of it, so `main` always works.

**How the owner approves alone.** GitHub does not let authors approve their own pull requests, so a rule asking for one approval would lock a single maintainer out. Instead, a required check called `Owner review` passes on red and yellow pull requests only when the owner has added the label `owner-reviewed`. Any new commit removes the label. When a second maintainer joins, replace this with code owner approval.

## When it fails

- **A check fails:** the pull request can't merge once the rules on GitHub are active.
- **A check is skipped that should have run:** `CI result` fails.

## Why this way

Silo is the model, with two deliberate differences. Silo closes pull requests from people who have not had one merged before, or been invited. acasa needs strangers to test and update catalogue apps, so it stays open. Silo has several maintainers, and acasa has one, so its rules must never wait for a second person.

## Tests

`actionlint` and `zizmor` check the workflows in `make check` and in `Security`.

## Not yet

- `Web`, `VM`, `Contracts`, `Risk` and `Owner review`, the merge queue and the automatic AI review arrive in step 1.
- `Security` doesn't check the licence of new dependencies.
- `Docs` doesn't check that every feature folder has a doc.
- While the repositories are private on GitHub's free plan, rulesets and the merge queue are unavailable. A failed check warns but does not block, and Renovate doesn't merge by itself.
- The race tests and builds run in a job of their own next to `Fast`.
- The workflow file itself comes from the pull request. The shared checks it calls are pinned to a commit of the `.github` repository.
