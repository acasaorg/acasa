# Root boundary

Status: Partial · Step 1 · Risk: Red · Code: cmd/acasa-hostd, cmd/acasad, cmd/acasa, internal/hostd

How acasa keeps the part that faces the network away from the part that can change the server. It protects the owner of the server when `acasad` has a bug or is taken over.

Working today: `acasa-hostd` listens only on a Unix socket, and refuses to start without root unless it runs with `--fake`. It accepts the first admin with the setup code, changes admins with proof, resets admins via `sudo acasa admin reset`, inspects open plans via `sudo acasa plan show <id>`, approves an update of acasa with proof, installs/starts/stops/removes signed curated apps through bundled `acasa-compose`, and keeps the audit log. `acasad` uses it for the setup, for admin passwords, for updates and for the apps of the store. It has no request for disks yet, so every rule about disks below is a rule for that code.

## Rules

- `acasad` has no root rights and no access to the Docker socket. Docker access is equivalent to root.
- `acasa-hostd` is root and never listens on the network. It accepts a fixed list of typed gRPC requests. It has no "run this command" request and never will.
- `acasad` asks for "install app `immich` version X with these settings" and passes the files of that version, which `acasa-hostd` compares with the checksums in its own list. `acasad` never sends Compose text or file paths that `acasa-hostd` would trust.
- `acasa-hostd` compares the files of an app with the list that it has from our GitHub, and validates the Compose YAML through `compose-go` itself. It then writes out the checked, fully resolved result and gives Compose *that* file, never the original. What was checked is exactly what runs.
- **The written file must mean the same when it is read again.** `compose-go` writes `$$` as `$`, and Compose would then replace variables a second time. So `acasa-hostd` doubles `$` in values, reads its own file again, compares, and runs nothing if anything differs. See the [design note](../design/2026-12-24-one-binary-and-compose.md).
- **Only Compose fields on a fixed list are accepted, everything else is refused.** Compose has fields that nobody expects: `provider` starts a program on the host, as root. The list lives in `internal/apps/check.go`. Changing it is always a red change.
- `privileged`, `network_mode` and the Docker socket are refused for every app, also with an exception in `app.yaml`. Allowing one is a change to this boundary that the owner decides. See [apps.md](apps.md).
- **The list alone is not enough, because an allowed field can hold a dangerous value.** So `internal/apps` checks the values too: an app gets only folders directly in its own data folder, which only root can swap for a link, and no volumes of Docker.
- **The file must stand on its own.** One YAML document only. No variable without a value, no `env_file`, `label_file`, `extends` or `include`, and no configs or secrets that come from elsewhere. Compose runs with an empty environment, `--env-file /dev/null` and an explicit `-f`, in a folder that only root can write.
- Deleting an app with its data, disk formatting, pool changes, restores, plugins that aren't in our list and developer mode require fresh step-up verification.
- `acasa-hostd` is the only verifier of step-up. It checks either a WebAuthn passkey assertion (`userVerification: "required"`) or the admin's Argon2id password against its own root-only `/var/lib/acasa/hostd/state/admin-credentials.json` (`0600`).
- **`acasa-hostd` keeps the plan, and gives out only a random ID and challenge.** The proof names the plan and can't bring another one. A plan gets one attempt, and expires after minutes. The number of open plans is limited, so that `acasad` can't fill the memory.
- **`RemoveApp` deletes data only after a confirmed plan with `DeleteApp`** for the same app, at most 15 minutes old. It is used up right before the folder of the app gets another name. Installing or starting the app ends it, and so do a restart of `acasa-hostd` and the end of the rights of the admin who gave it.
- **Remote access turns on, off or to another network only after a confirmed plan** with `SetRemoteAccess`. It names the provider, its server, the name of this server there and the key. `acasa-hostd` writes that down, with only the SHA-256 of the key, and the program of the provider refuses anything else. So somebody who has taken over `acasad` can't turn it on, and can't bring this server to another provider or server. They can end the connection. **When a person signs in on a page, they could do it with an account of their own,** because `acasad` gets the link to that page: when an admin turns it on without a key, and when the key of the server in the network has ended.
- **After setup, a missing or damaged credentials file is an error,** never a server that isn't set up yet. The file and its folder are flushed to disk with every change.
- **`acasad` can never set or replace an admin credential by itself.** `acasa-hostd` accepts a change only with proof of an existing credential.
- `acasa-hostd` keeps its own append-only audit log.
- **An archive for an update comes as bytes, never as a path,** and only after an admin has approved its version. `acasa-hostd` takes no byte more than the signed size.
- `acasa-hostd` can't start units. For an update and for remote access, it changes a file that systemd watches.

## How it works

**The requests** are in `proto/acasa/hostd/v1/hostd.proto`. That file is the whole list. Limits, files and what they mean after a crash are in the [design note](../design/2026-12-24-admin-proof.md).

**First credential.** It needs the installer's setup code, which `acasa-hostd` verifies and then destroys.

**Changing a credential.** The change goes to `acasa-hostd` first, with proof of an existing credential. `acasad` updates its own copy only after `acasa-hostd` confirms.

**Secrets in messages.** Go's Protobuf library prints fields marked `debug_redact`. So `internal/hostd/hostdv1/redact.go`, written by hand, hides them from `fmt`, `slog` and `encoding/json`, and a test fails when a message with a secret lacks it. A new field with a secret needs the `debug_redact` mark, because the test finds only marked fields. `String()`, `prototext`, `protojson` and printing a copy (`*m`) still show everything, so never use them for a log or an error.

**Audit log.** It is surfaced read-only in the Activity & Health timeline.

**An update of acasa** is the first plan that isn't about admins. `acasa-hostd` reads the list that `acasa-lists.service` has loaded, never one from `acasad`, checks it with the key inside its own release, and remembers the highest numbers that it has seen. [self-update.md](self-update.md) has the steps.

**During a self-update,** `acasa-updater` stops both services, copies `acasa.db` and the state of `acasa-hostd` as one matched set, and restores both together if the new version fails. The audit log is never restored. The rollback is added to it as a new entry, so an older version must accept entries written by a newer one. After a restore, `acasa-hostd` compares its state with the real system before it acts.

## When it fails

- **`acasad` is taken over:** it can hide a new version. It can't install one of its own or an older one. A withdrawn version is refused once `acasa-hostd` has seen the list that withdraws it.
- **A lost password** is reset only with `sudo acasa admin reset` on the server. It also works when the audit log can't be written or the journal of an update is damaged, and says so. Members stay, so look through them after a break-in.
- **A crash between the two copies of a credential:** `acasa-hostd` is right, and `acasad` repairs itself on start.

**Known limits, stated honestly:**

- A passkey signs one specific plan. A password passes through `acasad`, so a fully compromised `acasad` could capture and reuse it. Prefer passkeys wherever HTTPS is available.
- After five wrong passwords the password is locked for a minute. A compromised `acasad` can cause that again and again. Passkeys keep working, and `sudo acasa` must too.
- A compromised `acasad` could also show the admin a false description of a plan, so `sudo acasa plan show <id>` prints the real one on the server.

## Why this way

The Docker socket is equal to root, so whatever holds it must not face the network. The alternative, one root program that also serves the web, was rejected: a single bug in the web part would give away the whole server.

Curated-only apps are what make this boundary strong. Compose files that an admin adds or changes require the same step-up verification, because a Compose file can take over the host. The store can save such files, but `acasa-hostd` runs none yet.

Confidence is high. In [spike 4](../design/2026-12-24-files-and-proof.md), a client without root tried 21 ways around it and none worked.

## Tests

- `internal/hostd/remote_test.go`: remote access needs a password, only one provider is on, and no key is written down.
- `cmd/acasa-hostd/main_test.go`: refuses to start without root unless `--fake` is given.
- `cmd/acasa/admin_test.go`: `acasa admin reset` prints the new setup code, warns when `audit_incomplete` is set or the journal of an update is damaged, changes nothing during an update, and reports non-root refusal, stale/missing socket, and stdout write failures.
- `cmd/acasa/plan_test.go`: `acasa plan show` prints the real action, details, and expiry of an open plan without secrets or consuming it, strips terminal control/bidi characters, and reports non-root refusal or expired plans.
- `internal/hostd`: the attempts of spike 4 over a real socket, what the files mean after a crash, a damaged audit log, a reset by somebody who isn't root, one without the audit log, a restart after it, and root-only `GetPlan` without secret leakage. `update_test.go`: no change of an admin while an [update](self-update.md) is open, and a reset with a damaged journal. `release_test.go`: a wrong list, another archive, and approvals that ended.

## Not yet

Passkeys, and actions for disks.
