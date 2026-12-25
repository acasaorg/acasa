# Root boundary

Status: Partial · Step 1 · Risk: Red · Code: cmd/acasa-hostd, cmd/acasad

How acasa keeps the part that faces the network away from the part that can change the server. It protects the owner of the server when `acasad` has a bug or is taken over.

Working today: `acasa-hostd` listens only on a Unix socket, and refuses to start without root unless it runs with `--fake`. It accepts the first admin with the setup code, changes admins with proof, approves an update of acasa with proof, and keeps the audit log. `acasad` uses it for the setup, for admin passwords and for updates. Nothing about disks and apps is built.

## Rules

- `acasad` has no root rights and no access to the Docker socket. Docker access is equivalent to root.
- `acasa-hostd` is root and never listens on the network. It accepts a fixed list of typed gRPC requests. It has no "run this command" request and never will.
- `acasad` asks for "install app `immich` version X with these settings". It never sends Compose text, or file paths that `acasa-hostd` would trust.
- `acasa-hostd` loads the app from the catalogue, checks the signature, and validates the Compose YAML through `compose-go` itself. It then writes out the checked, fully resolved result and gives Compose *that* file, never the original. What was checked is exactly what runs.
- **The written file must mean the same when it is read again.** `compose-go` writes `$$` as `$`, and Compose would then replace variables a second time. So `acasa-hostd` doubles `$` in values, reads its own file again, compares, and runs nothing if anything differs. See the [design note](../design/2026-12-24-one-binary-and-compose.md).
- **Only Compose fields on a fixed list are accepted, everything else is refused.** Compose has fields that nobody expects: `provider` starts a program on the host, as root. The list lives in `internal/hostd`, so changing it is always a red change.
- `privileged` and `network_mode` are accepted only for a service whose exception is in the signed `app.yaml`. See [apps.md](apps.md).
- **The list alone is not enough, because an allowed field can hold a dangerous value.** Until values are checked too, no app is installed. Folders that an app mounts stay inside its own data folder, also when a part of the path is a symbolic link that the app made later. Volume names belong to the app. The Docker socket needs an exception.
- **The file must stand on its own.** One YAML document only. No variable without a value, no `env_file`, `label_file`, `extends` or `include`, and no configs or secrets that come from elsewhere. Compose runs with an empty environment, `--env-file /dev/null` and an explicit `-f`, in a folder that only root can write.
- Disk formatting, pool changes, restores, unsigned plugins and developer mode require fresh step-up verification.
- `acasa-hostd` is the only verifier of step-up. It checks either a WebAuthn passkey assertion (`userVerification: "required"`) or the admin's Argon2id password against its own root-only `/var/lib/acasa/hostd/state/admin-credentials.json` (`0600`).
- **`acasa-hostd` keeps the plan, and gives out only a random ID and challenge.** The proof names the plan and can't bring another one. A plan gets one attempt, and expires after minutes. The number of open plans is limited, so that `acasad` can't fill the memory.
- **After setup, a missing or damaged credentials file is an error,** never a server that isn't set up yet. The file and its folder are flushed to disk with every change.
- **`acasad` can never set or replace an admin credential by itself.** `acasa-hostd` accepts a change only with proof of an existing credential.
- `acasa-hostd` keeps its own append-only audit log.
- **An archive for an update comes as bytes, never as a path,** and only after an admin has approved its version. `acasa-hostd` takes no byte more than the signed size.
- `acasa-hostd` can't start units. For an update, it changes one file that systemd watches.

## How it works

**The requests** are in `proto/acasa/hostd/v1/hostd.proto`. That file is the whole list. Limits, files and what they mean after a crash are in the [design note](../design/2026-12-24-admin-proof.md).

**First credential.** It needs the installer's setup code, which `acasa-hostd` verifies and then destroys.

**Changing a credential.** The change goes to `acasa-hostd` first, with proof of an existing credential. `acasad` updates its own copy only after `acasa-hostd` confirms.

**Audit log.** It is surfaced read-only in the Activity & Health timeline.

**An update of acasa** is the first plan that isn't about admins. `acasa-hostd` checks the signed list with the key inside its own release, and remembers the highest numbers that it has seen. [self-update.md](self-update.md) has the steps.

**During a self-update,** `acasa-updater` stops both services, copies `acasa.db` and the state of `acasa-hostd` as one matched set, and restores both together if the new version fails. The audit log is never restored. The rollback is added to it as a new entry, so an older version must accept entries written by a newer one. After a restore, `acasa-hostd` compares its state with the real system before it acts.

## When it fails

- **`acasad` is taken over:** it can hide a new version. It can't install one of its own or an older one. A withdrawn version is refused once `acasa-hostd` has seen the list that withdraws it.
- **A lost password** is reset only with `sudo acasa admin reset` on the server.
- **A crash between the two copies of a credential:** `acasa-hostd` is right, and `acasad` repairs itself on start.

**Known limits, stated honestly:**

- A passkey signs one specific plan. A password passes through `acasad`, so a fully compromised `acasad` could capture and reuse it. Prefer passkeys wherever HTTPS is available.
- After five wrong passwords the password is locked for a minute. A compromised `acasad` can cause that again and again. Passkeys keep working, and `sudo acasa` must too.
- A compromised `acasad` could also show the admin a false description of a plan, so `sudo acasa plan show <id>` prints the real one on the server.

## Why this way

The Docker socket is equal to root, so whatever holds it must not face the network. The alternative, one root program that also serves the web, was rejected: a single bug in the web part would give away the whole server.

Curated-only apps are what make this boundary strong. If custom Compose files are added later, they require the same step-up verification, because a Compose file can take over the host.

Confidence is high. In [spike 4](../design/2026-12-24-files-and-proof.md), a client without root tried 21 ways around it and none worked.

## Tests

- `cmd/acasa-hostd/main_test.go`: refuses to start without root unless `--fake` is given.
- `internal/hostd`: the attempts of spike 4 over a real socket, what the files mean after a crash, a damaged audit log, and a reset by somebody who isn't root. `update_test.go`: no change of an admin while an [update](self-update.md) is open. `release_test.go`: a wrong list, another archive, and approvals that ended.

## Not yet

Passkeys, actions for disks and apps, catalogue checks, `sudo acasa admin reset` as a command (the request exists), and `acasa plan show`.
