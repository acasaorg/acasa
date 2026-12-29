# acasa

acasa is a community-driven open source project for home servers. It turns a Linux server into a home cloud: apps, files, backups and remote access behind one calm home screen.

> **In early development, not ready for real data.** There is no release yet. The [installer](docs/architecture/installer.md) works only from an archive that you build yourself.

## Install

From the first release on, one line installs acasa on a Linux server with systemd:

```bash
curl -fsSL https://orga.casa/install.sh | sh
```

Debian 13 and Ubuntu 26.04 are supported. Other distributions are allowed, and [installer.md](docs/architecture/installer.md) says what they need. Until that release, the address doesn't answer.

## What works today

- The five programs build, start and stop cleanly. The three that keep running answer a health check. `acasa-hostd` keeps the admin passwords and an audit log.
- `sudo acasa install` puts acasa on a server with systemd. Debian 13 and Ubuntu 26.04 are supported, and other distributions are allowed. `sudo acasa uninstall` takes acasa away again and keeps the data.
- `sudo acasa update <archive>` replaces it with a newer version, and brings the old one back with its data if the new one doesn't work.
- `acasad` serves the web interface: setting a server up, signing in, a home screen that shows how it is doing, and pages for people and one's own account.
- The API holds setup, signing in, sessions, accounts, jobs, live events and metrics. The TypeScript client for it is generated from the Go code.

Everything else is planned. The [build order](docs/architecture/build-order.md) lists the steps, and each doc says how much of it exists.

## How the programs fit together

```
 browser / companion app
          |
      +---v----+   gRPC, Unix socket   +-------------+
      | acasad |---------------------->| acasa-hostd |
      +---+----+                       +-------------+
          |      HTTP, Unix socket     +-------------+
          +--------------------------->| acasa-filed |
                                       +-------------+
```

| Program | Job | Runs as |
| --- | --- | --- |
| `acasad` | Web interface and API. The only one that faces the network | A normal user, without Docker access |
| `acasa-hostd` | Disks, Docker, shares, backups and updates | root, on a Unix socket only |
| `acasa-filed` | File work for one person | That person's own Linux user |
| `acasa-updater` | Replaces the other programs, and rolls back if that fails | root, for one update at a time |
| `acasa` | The command line | Whoever runs it |

`acasad` and `acasa-hostd` talk to each other already. `acasa-filed` can look into folders, send files, make folders and move, but nothing starts it yet. [Root boundary](docs/architecture/root-boundary.md) explains why they are separate.

## Build and run

You need Linux and [mise](https://mise.jdx.dev), which installs the right version of every tool.

```bash
mise install
make dev       # web interface on http://localhost:5173, with live reload
make check     # everything that must pass before a pull request
make build     # programs in bin/
make release   # an archive for the installer in dist/
```

`make dev` starts `acasa-hostd --fake`, which needs no root and never touches your computer. Never run `acasa-hostd` without `--fake` on a computer you care about.

## Docs

[docs/README.md](docs/README.md) lists every doc. Coding agents start with [AGENTS.md](AGENTS.md).

## Contributing

Read the [contribution guide](https://github.com/acasaorg/.github/blob/main/CONTRIBUTING.md). Report security problems privately, as the [security policy](https://github.com/acasaorg/.github/blob/main/SECURITY.md) explains.

## Licence

[AGPL-3.0-or-later](LICENSE). The API description in [`api/`](api) is [Apache-2.0](api/LICENSE), so that other apps can be built from it.
