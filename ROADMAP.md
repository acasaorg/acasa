# Roadmap

What we build next, in which order, and why. Every coding agent reads this before it starts something. Only the owner changes the order.

- **This file** says what comes now and why.
- [Build order](docs/architecture/build-order.md) says what really works and when each step is done.
- [Version 1 scope](docs/architecture/v1-scope.md) and [non-goals](docs/non-goals.md) say what we don't build.

## Now

**Task 1: start and stop one app in a virtual machine.** Stage: design. No code yet.

| | |
| --- | --- |
| **Goal** | `acasa-hostd` starts, stops and removes [Uptime Kuma](https://github.com/acasaorg/acasa-apps/tree/main/apps/uptime-kuma), and its data survives a restart |
| **Write first** | A note in `docs/design/`: the typed requests, who may call them, where the app's files go, and what happens on a power cut, a full disk, a missing image and a stopped Docker |
| **Read** | [root-boundary.md](docs/architecture/root-boundary.md), [apps.md](docs/architecture/apps.md), the notes about the [safety check](docs/design/2026-12-25-app-safety-check.md), [address](docs/design/2026-12-25-app-address.md) and [secrets](docs/design/2026-12-25-app-secrets.md), then `internal/apps`, `internal/catalogue` and `internal/hostd` |
| **Leave alone** | The web interface, the gateway, updates, backups, and every other app |
| **Risk** | Red. It gives the root program its first power over Docker |
| **Done when** | In a virtual machine, the app starts from a list signed with the test key, answers, stops, starts again with its data, and is removed. An app that asks for full rights is refused |

## Every feature goes this way

**First the design, then the code. No exceptions, also not for small features.** A wrong idea costs one page to correct on paper, and weeks once code, tests and other features depend on it. Agents also follow what is written, so a clear design saves the tokens they would spend on searching and guessing.

1. **Design.** Write the note with the skill `plan-feature`: the goal, what is out of scope, the options and why this one, how it fits the architecture, how it looks if it has a screen, how it fails, and how we see that it works. A small feature needs half a page.
2. **Several agents check the idea,** before any code. None of them wrote the note, and they don't see each other's answers. At least two different models take part, because one model repeats its own mistakes.
   - **Is it a smart choice?** Do we need it now? Is there a simpler way, or something we already have?
   - **How does it break?** Lost data, rights, power cuts, two people at once.
   - **Does it fit?** Does the note match the real code, the architecture and the other docs? For a feature that isn't red, this agent can answer the second question too.
3. **The owner decides,** after reading the note and what the agents found. Only then does code start.
4. **Architecture doc.** The rules of the new part go into `docs/architecture/`, marked as planned.
5. **Build the thinnest version** that goes through every layer, in small commits. The doc changes with the code.
6. **Another agent checks the code,** with the skill `review-change`. It didn't write it.
7. **Prove it** with the skill `finish-feature`, update the table in [build-order.md](docs/architecture/build-order.md), and set the next task here.

## Don't waste work

- **One task at a time.** Work only on what is under "Now".
- **Read what the task names.** Search further only when something is missing there.
- **Test once.** `make check-changed` while working, `make check` once before a push. Slow tests run only when the task needs them. Repeat a test only if it has already failed by chance, and at most ten times.
- **One round of checking.** A second round only if the first found something serious.
- **Found another problem?** Write one line under "Found on the way" and go on. Fix it now only if it blocks the task or loses data.
- **Two failed attempts?** Stop, and tell the owner what was tried.

## The order, and why

The rule behind it: **first what everything else depends on, then what could lose data, then comfort.** Many parts of acasa are written but have never met. Each task joins some of them, and the next one relies on that.

| # | Task | Why we need it | Why at this place |
| --- | --- | --- | --- |
| 1 | `acasa-hostd` starts and stops one app | Apps are why people install acasa, and none runs today | The store, gateway, updates and backups of apps all need a running app. It is also the largest unknown |
| 2 | "Install" in the store does it | Today the button only saves a setup | Needs 1. The signed list, the check of the app and the admin's proof must work before anybody can press it |
| 3 | Open the app through acasa, and remove it | An app that only runs is of no use. What is left behind fills the disk | Needs 2. The gateway is written, and meets its first real app here |
| 4 | Update the app, and go back | Tested updates are acasa's first promise | Needs an app with data. Before backups, because both save the app's data, and going back is the smaller case |
| 5 | Back up, and restore on an empty machine | Without it, nobody should put their own data on acasa | Needs 4. Before real use, because afterwards the data is real |
| 6 | Real signing key, first private release, a spare PC that stays on | Only daily use shows what tests miss | Needs 1 to 5, otherwise there is nothing to use. Before new features, so that each later one is tried for real |
| 7 | Files for one person | The second reason to install acasa | The file worker is written, but nothing starts it. After backups, because it holds the data people would miss most |
| 8 | Disks: health first, then one disk, then pools | More space, and a warning before a disk dies | The most dangerous part. It needs working backups and a spare PC. One disk is enough until then |
| 9 | Remote access with Tailscale, then the first public release | Using acasa away from home | It opens the server to the outside, so what it opens must be solid first |
| 10 | Android app | Files and alerts on the phone | It needs files, remote access and an API that no longer changes much. An installed app can't be corrected as fast as a web page |

Shares for Windows and Mac follow task 8, and more apps are added from task 6 on, one at a time.

## Not now, and why

| What | Why it waits |
| --- | --- |
| NetBird, Pangolin, WireGuard, Headscale | One way in has to work first. Each one more must be tested and kept safe |
| Pairing a phone | There is no phone app to pair |
| New tools for AI assistants | They can only report on what acasa does, and that is still little |
| Passkeys, authenticator codes, rights to single folders | Written in part. Signing in works, and only the owner uses acasa. They come before other people do |
| iOS app | After Android has been used daily. Two apps at once double every mistake |
| Changing an app's Compose file | The normal way has to be safe first |
| A new look | The interface is good enough to use, and real use will show what to change |

Code that exists for these stays, but nobody extends it. Only security problems in something that runs are fixed.

## Found on the way

One line each. The owner decides when they come up.

- NetBird's libraries have known security problems. Nothing starts that provider. Update them before it is used, because `checks.sh` fails until then.
- `TestAStopEndsACopyCleanly` in the files tests failed once by chance.
- The store saves apps that ask for full rights, and some of its errors repeat what somebody typed. Both belong to task 2.
- `AGENTS.md` and `pull-requests.md` disagree on when risky changes need the full `checks.sh`.
