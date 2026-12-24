# Plugins

Status: Planned · Step 5 · Risk: Yellow · Code: internal/plugins, sdk

Programs that extend acasa through a fixed contract. In v1 there is one public kind: [remote access](remote-access.md) providers.

## Rules

- **There is no sandbox.** A plugin may ask to run as root. The install screen says "This plugin can control your whole server".
- Each plugin runs as a Linux user of its own, never used by an app or another plugin, unless it asked for root.
- Catalogue plugins are signed. Unsigned ones need step-up verification by an admin.
- Only the remote access contract is public in v1.
- Once stable, contracts only grow. Removing or renaming anything means a new version, such as `remote_access.v2`. An `alpha` contract may change in any release.
- Plugins bring no JavaScript of their own in v1.
- Plugins are never installed through [MCP](mcp.md).
- `sdk/` is Apache-2.0. AGPL code must never enter it.

## How it works

A plugin is a separate process with a `plugin.json` manifest. It serves gRPC on a Unix socket, as its own systemd unit, `acasa-plugin@<id>`. systemd gives restarts, logs and resource accounting for free, and network providers stay connected while `acasad` restarts for an update.

**Screens.** Plugins describe their settings forms and status cards declaratively, with JSON Schema and structured card definitions. There are no `mount()` bundles. So they always match our design, and a plugin can't break the interface.

**Other extension points,** such as notification channels, auth providers, scheduled tasks and event consumers, are written as clean internal Go interfaces first. They are promoted to public gRPC contracts after 1.0, once real implementations prove their shape.

**The SDK** stays in `sdk/` in this repository, as its own Go module, `github.com/acasaorg/acasa/sdk`, through v1.0. It moves to `acasa-plugin-sdk` only when external plugin authors depend on it. The signed list of plugins then goes into `acasa-plugins`. Each plugin gets a repository of its own, `acasa-plugin-<name>`, moved out of `providers/` once the remote access contract is stable.

## When it fails

- **A plugin crashes:** systemd restarts it. `acasad` keeps running.
- **A plugin is malicious:** nothing contains it. That is why the install screen warns, and why the list is signed.

## Why this way

A sandbox for a program that manages the network would promise more than it can keep, so we say honestly what a plugin can do. Loading plugins into `acasad` was rejected: they would stop with it, and a crash would take acasa down.

## Tests

None yet. The planned `Contracts` check fails when `proto/` loses or renames something without a new version.

## Not yet

Everything. `sdk/` and `providers/` don't exist.
