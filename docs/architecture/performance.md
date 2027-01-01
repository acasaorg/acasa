# Performance

Status: Partial · Step 1 · Risk: Green · Code: web

How fast acasa has to be, and how it stays that way. The limits are release requirements.

## Rules

**Speed limits, checked in the test VM:**

| What | Limit |
| --- | --- |
| Home screen usable on the home network, first visit | 1 second |
| Response to any tap or key | 100 ms |
| Scrolling a folder of 50,000 files | No dropped frames on a mid-range phone |
| Memory of all three programs when idle, without plugins | 100 MB |
| Processor use when idle | Under 1% of one core |

- Backend responsiveness, runtime memory, and idle CPU limits are enforced throughout development. Strict first-visit frontend bundle-size caps are deferred until the feature set is complete; routes and heavy editors still lazy-load on demand.
- Never raise a limit to make a check pass.
- Show a result immediately only for safe, reversible actions, and undo it if the server refuses. Never do this for deleting, disks, updates or restores.
- Server data lives in the cache of TanStack Query. Don't copy it into other state.
- No polling, no refresh button and no full-page spinner. The only exception is an open page while [acasa is replaced](self-update.md).

## How it works

- Load a page's data when the pointer or finger reaches its link, not after the click. A page never waits for it: it opens with what is known. One second after the first page, the browser fetches the code of the others.
- Nothing waits for an animation. Only `transform` and `opacity` move, because the browser does that without laying out or painting the page again. The rules are in [design-system.md](design-system.md).
- Live data arrives through server-sent events and updates the TanStack Query cache.
- Browsers allow only a few connections to one plain HTTP address. All tabs share one live-update connection, or a seventh tab would freeze. A `SharedWorker` in `web/src/features/live` holds it. Where a browser has none, each tab connects by itself.
- `acasad` sends scripts and styles compressed with gzip, which the build prepares. Browsers accept better ones only over HTTPS.
- `acasad` keeps the newest numbers of the server and sends them to a browser as soon as it connects. The home screen doesn't wait for the next measurement.
- Show the last known state at once, then correct it. Use placeholders shaped like the content.
- The first screen never waits in a `Suspense` of React. After a fallback, React holds the content back for up to 300 ms, also when it is there already. `main.tsx` loads the texts before the first page, and `shell/late.tsx` shows an empty page until the code has come.
- Only the current page's code is downloaded. The terminal, editor and charts will load when first opened.

## When it fails

A pull request that breaks a limit doesn't merge. Make the change smaller or faster, or load it later.

## Why this way

The limits are release requirements, so `make verify` checks them instead of trusting people to notice. No alternative was recorded.

## Tests

`make e2e` opens ten tabs at once, and checks these limits:

- **Home screen and keys:** the first visit, and how long the search takes to appear. A busy computer gets three attempts.
- **Memory and processor** of all three programs when idle, after somebody has signed in.

These run on the computer of the developer, not in the test VM. See [pull-requests.md](pull-requests.md).

## Not yet

- Scrolling a folder of 50,000 files, which arrives with the file manager in step 2.
- First-visit bundle-size tightening, deferred until the core feature set is finished.
