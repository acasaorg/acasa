# Plugins

Status: Partial · Step 5 · Risk: Red · Code: proto/acasa/remote_access/v1alpha1, sdk/remoteaccess, internal/plugins

Programs that extend acasa through a fixed contract. In v1 there is one public kind: [remote access](remote-access.md) providers.

Working today: `internal/plugins` strictly parses `plugin.json` manifests (rejecting unknown and duplicate keys, `$ref` schemas, and JavaScript bundles; limiting v1 to `remote_access`), compares the manifest with the checksum in our list before it looks at any file, verifies the plugin binary's SHA-256 digest and permissions component-wise through `os.Root` without following symlinks or permitting setuid/world-writable binaries, flags plugins that aren't in the list for admin step-up and all unsandboxed plugins with the full-control warning, and renders hardened systemd `acasa-plugin@<id>` units with an isolated `StateDirectory`.

## Rules

- **There is no sandbox.** A plugin may ask to run as root. The install screen says "This plugin can control your whole server".
- Each plugin runs as a Linux user of its own, never used by an app or another plugin, unless it asked for root.
- **The ID in the manifest is the name of the provider,** such as `tailscale` or `headscale`. `acasad` compares it with what the plugin at the socket calls itself.
- **Plugins in our list are trusted because the list comes from our GitHub,** like the [releases](releases.md). It has the checksum of each manifest, and the manifest has the one of the program. Others need step-up verification by an admin.
- Only the remote access contract is public in v1.
- Once stable, contracts only grow. Removing or renaming anything means a new version, such as `remote_access.v2`. An `alpha` contract may change in any release.
- Plugins bring no JavaScript of their own in v1.
- Plugins are never installed through [MCP](mcp.md).
- `sdk/` is AGPL-3.0-or-later, like the rest of acasa, and so is every plugin that uses it.

## How it works

A plugin is a separate process with a `plugin.json` manifest. It serves gRPC on a Unix socket, as its own systemd unit, `acasa-plugin@<id>`. systemd gives restarts, logs and resource accounting for free, and network providers stay connected while `acasad` restarts for an update.

**Screens.** Plugins describe their settings forms and status cards declaratively, with JSON Schema and structured card definitions. There are no `mount()` bundles. So they always match our design, and a plugin can't break the interface.

**Other extension points,** such as notification channels, auth providers, scheduled tasks and event consumers, are written as clean internal Go interfaces first. They are promoted to public gRPC contracts after 1.0, once real implementations prove their shape.

**The SDK** stays in `sdk/` in this repository, as its own Go module, `github.com/acasaorg/acasa/sdk`, through v1.0. It moves to `acasa-plugin-sdk` only when external plugin authors depend on it. The list of plugins then goes into `acasa-plugins`. Each plugin gets a repository of its own, `acasa-plugin-<name>`, moved out of `providers/` once the remote access contract is stable.

**Working today:** `proto/acasa/remote_access/v1alpha1/remote_access.proto` defines the contract and generates into `sdk/remoteaccess/v1alpha1`. `sdk/remoteaccess` has the provider interface, guarded gRPC adapter, Unix socket server and client, gateway token and header helpers, and local listener peer checks. `sdk/remoteaccess/conformance` runs the reusable contract tests. A test in `sdk/sdk_test.go` forbids imports from `internal/`.

## When it fails

- **A plugin crashes:** systemd restarts it. `acasad` keeps running.
- **A plugin is malicious:** nothing contains it. That is why the install screen warns, and why only we can change the list.

## Why this way

A sandbox for a program that manages the network would promise more than it can keep, so we say honestly what a plugin can do. Loading plugins into `acasad` was rejected: they would stop with it, and a crash would take acasa down.

## Tests

The SDK conformance suite and unit tests cover the `remote_access.v1alpha1` contract and its guardrails. A test forbids imports of the rest of acasa under `sdk/`. `internal/plugins` tests manifests in the list and others, a changed manifest, unknown JS-bundle rejection, symlink binary escape refusal, and systemd unit injection protection. `make check-contracts` fails when `proto/` loses or renames something without a new version.

## Not yet

Installing and starting the systemd units, the list of plugins, and settings forms from JSON Schema. `acasad` has the client (`internal/remoteaccess`), and the page for Tailscale and Headscale is written by hand.
