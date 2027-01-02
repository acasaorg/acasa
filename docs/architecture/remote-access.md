# Remote access

Status: Partial · Step 5 · Risk: Yellow · Code: proto/acasa/remote_access/v1alpha1, sdk/remoteaccess, internal/remoteaccess, providers/wireguard, providers/tailscale, providers/pangolin, providers/netbird

Reaching acasa and single apps from outside the home. Built on a contract that fits any provider, with Tailscale first.

**Tailscale and Headscale are complete in the code, and no real server has used them yet.** An admin turns one of them on at `/settings/remote` with their password. What is missing is under [Not yet](#not-yet).

## Rules

- All remote access management in `acasad` talks exclusively to the provider-agnostic gRPC contract, never to provider-specific code directly.
- **The Protobuf package is `remote_access.v1alpha1` until Pangolin also runs on it.** A contract proven by one provider is shaped like that provider, and "contracts only grow" would keep its mistakes forever.
- Every app request goes provider → `acasad` gateway → app, so sign-in and access rules always apply.
- Create a Tailscale node for an app only when that app is shared with someone outside the household.
- A provider that receives requests on a local port accepts them only from its own process or one that it started, and checks that for each connection. A connection that is already closed is refused, because its port may belong to another program by now. Otherwise any program on the server could claim to be anybody.
- **acasa and the apps of the household share one name in the network,** and each app has the port that it has at home. Browsers share cookies between the ports of a name, so this is only right because the gateway [seals them](apps.md#cookies), as at home. An app that is shared with somebody outside the household gets a name of its own, and never a path of another one.
- If the server already runs Tailscale, detect it and say so. acasa runs a node of its own beside it and publishes nothing through the other one, because it couldn't tell who is calling. Never install a second daemon silently.
- We run no relay.

## How it works

**Tailscale and Headscale are a part of acasa's release.** `acasa-provider-tailscale` runs as `acasa-tailscale.service` or `acasa-headscale.service`, and only after an admin has turned it on:

- `acasa-hostd` writes `/var/lib/acasa/hostd/remote/<provider>` after a [plan with the password](root-boundary.md#rules), and removes the file of the other one. Without that file, systemd skips the units, also when the server or an update starts all of them.
- It then creates `change-remote`, and `acasa-remote.path` starts a service that removes this file, stops all these units and starts the one that is wanted. A change that comes meanwhile creates the file again, so the service runs again and nothing is lost.
- The file says which server, which name and which key an admin has approved. systemd hands it to the program, which refuses to connect anywhere else. Without a key, a person signs in on a page of the network, and nobody checks here whose account that is. A request without the approved key gets no such page before the server has joined.
- **Each time an admin turns it on, the server joins anew.** The file has an ID, and with another one the program forgets its account, also for the same network. Otherwise Tailscale would ignore a new key and go back into the old network. Only the key of the machine stays, so that the network knows the server again and gives it the same name. An old network lists the server as offline until somebody removes it there.
- While an update or a restore is tried out, systemd skips these units. Otherwise somebody could change something from outside that is lost when acasa goes back.
- systemd opens `/run/acasa-<provider>.sock` for `acasad` alone and hands it to the program. So nobody else can talk to the program, and it needs no folder that others can enter.
- The program runs as a user that systemd makes for it, without rights, and not in the group `acasa`. Whoever is in that group reaches `acasa-hostd`.
- Its identity in the network is in `/var/lib/private/acasa-<provider>`, outside `/var/lib/acasa`, because that is where systemd keeps the folder of such a user. No backup has it, so two servers never share one.

**`acasad` keeps the connection** (`internal/remoteaccess/keeper.go`). One loop compares what the admin chose with what the provider says, and brings it there: after a start of either of them, when the provider says something new, and every 15 seconds. So a new app is there after 15 seconds at most, and nobody reaches one that is gone. Nothing has to be repeated by hand, and `acasad` never saves a key.

- acasa and each installed app have a socket of their own in `/run/acasad`, and the provider sends the visitors there. Every program on the server may connect to these sockets, so a request counts only with the token that `acasad` gave to the provider (`front.go`).
- The name in the request must be the one that the network gave to acasa or the app. Otherwise the answer is `421`.
- Before anything else, `acasad` asks the provider who the visitor is. Devices that belong to nobody, such as those with a tag or from another network, get `403`, also on the sign-in page. A connection that stays open is asked about again every minute.
- The limit for wrong passwords counts for each device that the provider names, so one visitor can't lock out the others, not even on another device of the same account.
- Whoever opens an app without being signed in comes to the sign-in page on the same name.
- Whoever is signed out, or loses the account or an app, is out at once, also from a WebSocket that is open.
- A stop of `acasad` leaves the node connected. Only turning remote access off disconnects it, and that also needs the password.

| Call | What it does |
| --- | --- |
| `GetCapabilities` | Declares per-app sharing, HTTPS, private or public reach, the kind of identity, and the settings as a JSON Schema |
| `SetGatewayToken` | Hands over the secret that proves a request came through this provider. New at every connection, only in memory |
| `Connect`, `Disconnect` | Sign in and sign out. They return at once |
| `WatchStatus` | The current state, reachable URLs and what the admin has to do, then every change |
| `Publish`, `Unpublish` | Expose one app or service, HTTP or TCP, to the private network or to the internet |
| `IdentifyPeer` | Who is behind this request: a permanent user, a device, or only a name |
| `MakeDevice`, `SetDevices` | Only for WireGuard: a new device, and the list of those that may come in, each with the apps that it may reach |

- **The provider passes on an opaque reference to the caller,** not a network address, because Pangolin knows the caller from headers. `acasad` hands it back to `IdentifyPeer`.
- **While an app changes its audience, the stricter one counts,** also after a change that failed. Otherwise a visitor from the internet could count as a person of the private network for a moment. The provider also forgets every reference that it gave out before the change.
- **A provider never widens the reach.** If it can't publish to the private network only, it refuses.
- **Stopped means unreachable.** `Unpublish` and `Disconnect` succeed only once nobody can reach the app and its open connections are closed, WebSockets too. Otherwise they return an error, and the app or the provider stays in the status as failed, so that nobody believes it is private again. `acasad` keeps that itself until another call has worked, even if the plugin forgets the app or starts again. After a `Disconnect`, nobody signs in through the provider until the next `Connect`. Another protocol closes the open connections as well. While a stop has failed, the provider itself lets nobody through, and keeps the local port that the network may still send visitors to, so that no other program gets them.
- **An app is ready only while its provider is.** Before `Connect` and after `Disconnect`, no app shows an address.
- **`IdentifyPeer` asks at that moment,** never from memory. Whoever lost access is nobody, also with a reference from before, and so is everybody while the provider can't find out.
- **One app never holds up another.** `acasad` limits the time of each call to a plugin, and only changes of the same app wait for each other.
- **A header of the visitor never decides who they are.** The SDK lists the headers in which proxies name an address.
- **The socket decides which provider it is,** not the plugin. `acasad` knows which plugin it started there, refuses any other name before handing over the token, and gives every identity that name. A plugin that lies can only invent people of its own provider.
- **What a plugin says is only shown after a check:** links to sign in have to be `https`, addresses of apps `https`, `http` or `tcp`, and names are cut and lose their control characters.
- **TCP has no identity.** The gateway can't check who is calling, and the interface says so.

The exact contract is in the [design note](../design/2026-12-24-remote-access-contract.md). What each provider can do, and what changes in the contract for it, is in [a second one](../design/2026-12-24-more-remote-access-providers.md).

**Working today:** the contract lives in [`proto/acasa/remote_access/v1alpha1/remote_access.proto`](../../proto/acasa/remote_access/v1alpha1/remote_access.proto) and generates Go and gRPC code into `sdk/remoteaccess/v1alpha1`. The Go module `github.com/acasaorg/acasa/sdk` provides:

- `sdk/remoteaccess`: the `Provider` interface, guarded gRPC adapter, `Serve`/`ServeWithOptions`/`ListenUnix`, and `DialUnix` client.
- `sdk/remoteaccess`: `GatewayToken` keeps the forwarding token in memory, compares it with `crypto/subtle`, replaces it on rotation, refuses forwarding before it is set, and strips `X-Forwarded-*`, `Forwarded`, `Remote-*`, `X-Acasa-*` and the headers in `VisitorAddressHeaders`, in which other proxies name the address of a visitor, also written with underscores, before adding its own token and opaque peer reference.
- `sdk/remoteaccess`: `LocalPeerAuth` and `AllowOnlySameProcess` check Unix socket peer credentials or loopback TCP `/proc/net/tcp` and `tcp6` inode owners against the plugin's own process tree.
- `sdk/remoteaccess/v1alpha1/redact.go`: hides gateway tokens, settings, sign-in links and device keys when a message is printed or logged, because Go ignores `debug_redact`. It is written by hand. `String()` and `protojson` still show everything, so never log their result.
- `sdk/remoteaccess/conformance`: a reusable contract test suite providers run against themselves. A provider brings guests of its own (`conformance.Guests`): somebody who visits an app or opens a connection, a way to take away their access, and ways to make its network fail or lose an answer. With them, the suite checks the rules above, that an address or a name is never a permanent ID, and that references from before a change of the audience are forgotten. It also checks the guests, because one that is set up wrongly would hide mistakes. Without guests, it skips almost all of that. WireGuard, Tailscale, Headscale, Pangolin and NetBird all bring guests and pass the suite.
- `providers/wireguard/tunnel`: an in-process `wireguard-go` and gVisor userspace TCP-only tunnel with per-device/per-app rules, connection limits, keepalives, immediate `Abort()` on removal/revocation, and QR-code settings generation (`PrivateKey` redacted from formatting and JSON).
- `providers/wireguard/provider` and `providers/wireguard/cmd/acasa-provider-wireguard`: implements `remote_access.v1alpha1` over the userspace tunnel with optional `server.key` persistence (`0600`), external UDP reachability check hook, per-app HTTP reverse proxy (gateway token check and header stripping) and TCP forwarder, ephemeral QR device generation, and immediate peer-ref invalidation on device removal.
- `internal/remoteaccess`: provider-agnostic `acasad` plugin manager (`Manager`) and orchestration controller (`Controller` + `db/migrations/0012_remote_access.sql`). `Manager` dials any `remote_access.v1alpha1` plugin over a Unix socket (`sdk/remoteaccess.DialUnix`), caches immutable capabilities, rotates a fresh in-memory `GatewayToken` on every connect/reconnect, watches `WatchStatus` with automatic recovery on plugin restart, enforces capability and audience-downgrade guardrails, strips forwarded headers unconditionally, and converts verified `IdentifyPeer` responses into `accounts.Peer`. `Controller` persists non-secret provider selection (`tailscale` or `headscale`, never storing auth keys) in SQLite, lists `netbird` and `pangolin` as planned, saves the setup of the app `headscale` (with Headplane, its web page, if wanted) through `internal/appstore` when the admin wants a control server of their own, which needs a public HTTPS address, exposes `/api/v1/remote-access/{status,config,connect,disconnect}`, and publishes live `remote_access` SSE notifications via `internal/live`. `acasad` offers a control server of their own only with `--fake`, because it can't give Headscale a public address yet.
- `providers/tailscale/proxyproto`, `providers/tailscale/provider`, and `providers/tailscale/cmd/acasa-provider-tailscale`: implements `remote_access.v1alpha1` for both `tailscale` and `headscale` from one codebase using embedded `tailscale.com/tsnet` (`v1.106.8`), built with `-tags ts_omit_logtail` (and `TS_NO_LOGS_NO_SUPPORT=true`) so no logs or telemetry are uploaded. Enforces strict PROXY protocol v1/v2 parsing and double-WhoIs verification (Danger 5), control-server pinning ignoring `TS_CONTROL_URL` and existing host `tailscaled` socket detection (Danger 6), tagged-device/subnet-router/Funnel/forwarding-header refusal (Danger 7), live `WhoIs` re-verification on `IdentifyPeer`, opt-in Tailscale Services (`use_services=false` default, `advertise_tags`, `ListenService` in TCP mode with `PROXYProtocolVersion: 2`, `AllowOnlySameProcess` loopback PID + `TCP_ESTABLISHED` check, and `untagged_service_host` refusal), Headscale capabilities (`shares_single_apps=false`, no HTTPS, no Services, no cross-network `shared_outside` sharing) with server-pinned realm (`hs|<url>|<serverPubKey>|<nodeID>`) + `must_match` + cross-server isolation (Danger 1), `0700`/`0600` state permissions, dedicated node per `shared_outside` app (Tailscale).
- `providers/pangolin/provider` and `providers/pangolin/cmd/acasa-provider-pangolin`: implements `remote_access.v1alpha1` for Pangolin + Newt (both private and public internet HTTP/TCP publications) with dedicated `LocalPeerAuth`-wrapped random loopback listeners and reverse proxies per publication, Newt `>= 1.19.0` enforcement (Danger 2), native/`sub`/`oid` permanent-identity gating with NFKC checks (Danger 3), loopback peer-PID enforcement via `remoteaccess.LocalPeerAuth` (Danger 4), and live uncached `IdentifyPeer` API verification (Danger 9). The binary currently requires `--fake` until the live Newt subprocess and Pangolin HTTP API client are wired.
- `providers/netbird/provider` and `providers/netbird/cmd/acasa-provider-netbird`: implements `remote_access.v1alpha1` for NetBird using embedded userspace peers (`github.com/netbirdio/netbird/client/embed`, `v0.86.1`, no root, `BlockLANAccess` and `DisableClientRoutes` enabled, `0700`/`0600` state files). Runs one isolated NetBird peer per published app (preventing cross-app cookie sharing), supports private HTTP/TCP and public `AUDIENCE_INTERNET` via `Expose` (HTTPS only with `Expose`, never signing in), pins `realm` to `netbird:<managementURL>:<ownPeerPubKey>` (Danger 1), uses live `IdentityForIP` for `DEVICE_KEY` when no API token is given, and with a read-only API token queries `/api/peers?ip=...`, `/api/routes`, `/api/networks/routers`, and `/api/users` live on every `IdentifyPeer` (enforcing exact single-IP match and full-name comparison, excluding routing peers per Danger 8, requiring `confirm_immutable_user_ids` on self-hosted servers and NFKC non-email/non-name checks per Danger 3, and returning `NONE` on API errors or expired tokens without falling back to `DEVICE_KEY` per Danger 9).

The adapter refuses unspecified or unsupported protocols and audiences, validates JSON settings, enforces device-management capabilities and device list uniqueness, and removes signing identities from empty realms, names and internet publications. The module has its own `sdk/LICENSE`; a test refuses any import of `internal/`.

A provider is a [plugin](plugins.md): a systemd unit of its own, so it stays connected while `acasad` restarts. Its identity is used for [signing in](network-identity.md).

**Planned for v1.0, as a deep integration:**

| Provider | How | Per-app sharing | HTTPS | Identity | Root |
| --- | --- | --- | --- | --- | --- |
| **Tailscale** | `tsnet` library; an existing `tailscaled` on the host is detected | One node for the household, and one per app that is shared outside | Yes | Permanent user ID through WhoIs | No |
| **Headscale** | The same `providers/tailscale` binary (`--mode=headscale`), pointing at your own control server (self-hosted Headscale/Headplane stack arrives once public HTTPS lands in Task 11) | Private tailnet access to acasa and its apps (`shares_single_apps=false`, no Services) | No | Permanent user ID, valid on that server only | No |

Each outside-shared Tailscale app runs its own node, which costs memory. The household uses a single acasa node. The provider can also use Tailscale Services, but no page offers them.

**Before v1.0, on the same contract (Task 11b in [ROADMAP.md](../../ROADMAP.md)):**

| Provider | Planned integration | Per-app sharing | HTTPS | Identity |
| --- | --- | --- | --- | --- |
| **WireGuard** | `wireguard-go` inside the plugin, without root. A QR code per device, and an open router port, tested from outside before enabling | One address in the tunnel per app | No | The device, linked to a person |
| **Pangolin** | Newt plus the Pangolin API | One resource per app, private or public | Yes, on your domain | Permanent user ID on private resources, under conditions. Only a name on public ones |
| **NetBird** | `client/embed` library | One peer per app | Only for public apps | Permanent user ID with an API token that may only read, under conditions. Otherwise the device |

Without HTTPS, passkeys and installing the web app don't work, but the tunnel still encrypts everything. See [https.md](https.md).

## When it fails

- **`acasad` restarts:** the provider stays connected. Nobody comes in until `acasad` is back, and then everything is as before.
- **The provider restarts:** it starts without apps, and `acasad` connects and publishes again.
- **The provider wants to connect with other details than an admin approved:** the page says so and asks for the password again (`remote_not_approved`).
- **The key of the server ends, or somebody removes it from the network:** the page says so and has the link to sign in again. Whoever opens the link first decides the account.
- **An admin turns it off or changes it from outside:** it works, but the connection ends, so the page can't show it.
- **The provider can't start or stops:** the page says that it isn't there, and `acasa doctor` names the unit that failed.
- **acasa comes back from a backup:** remote access is off, and an admin turns it on again.
- **Turning it off fails:** the page doesn't say that it is off until it is.
- **An app or the provider couldn't be stopped:** the status shows it as failed until it has worked. After a restart, `acasad` no longer knows about it, because it doesn't save this yet.
- **The provider is down or the internet is off:** acasa works at home as before.

## Why this way

Remote access is part of the product, so it can't depend on one company's service. The alternative, building Tailscale directly into `acasad`, would be faster to write and hard to leave.

Confidence in the contract is medium: one provider can't prove a shared contract. Change it if spike 3 or the paper mapping shows a bad fit.

## Tests

- `sdk/remoteaccess` runs the conformance suite against a full fake and a private-only fake provider, and against fakes with one mistake each that it has to notice. It also tests token rotation and header stripping, socket permissions and stale cleanup, identity downgrades also while an app changes its audience, that no secret of the contract is printed, and local listener rejection of foreign processes and non-loopback callers.
- `sdk/sdk_test.go` parses every Go file under `sdk/` and fails if one imports `github.com/acasaorg/acasa/internal/`.
- Spike 3: publish one app through Tailscale, and verify isolation per app, HTTPS, the permanent user ID and detection of an existing daemon. Measure memory for 1, 5 and 10 nodes.
- `providers/wireguard/tunnel` runs both ends of a WireGuard tunnel in one process. Its tests try to reach an app, a device or a port of the server that isn't allowed, to pose as another device, to disturb its connections, and to go on after being removed.
- `providers/wireguard/provider` passes the `sdk/remoteaccess/conformance` suite and tests two real in-process WireGuard devices reaching only their own apps, stripping forged headers, refusing forwarding before `SetGatewayToken`, invalidating `peer_ref` after removal, persisting `server.key` (`0600`), and rejecting an unreachable UDP port.
- `web/e2e/remote-access.spec.ts`: the page, with the pretended providers of `--fake`, and that members don't see it.
- `test/vm/remote_access_test.go` (`TestRemoteAccess`): a real Headscale server and three devices in a virtual machine. One opens acasa and Uptime Kuma, one guesses passwords, and one with a tag gets nothing. Everything starts again once, and turning it off ends open connections.
- `internal/remoteaccess/keeper_test.go`: apps come and go, both sides restart, somebody asks without the token, with another name or from an unknown device, and turning it off.
- `internal/remoteaccess` tests live gRPC Unix-socket management against a stub `remote_access.v1alpha1` server, verifying gateway token rotation across plugin restarts, unconditional header stripping, forged-token rejection, halfway-failed audience downgrade to `NAME_ONLY`, refusal to widen reach, and conversion into `accounts.Peer`.
- `providers/tailscale/proxyproto` and `providers/tailscale/provider` pass `sdk/remoteaccess/conformance` with `conformance.Guests` (both `TestConformanceTailscale` and `TestConformanceHeadscale` using a breakable backend, plus `TestConformanceTailscaleLive` using live `tsnet` callers against `testcontrol` + local `integration.RunDERPAndSTUN` on `127.0.0.1`). `TestHeadscaleRealServerAndRebuild` runs an end-to-end test against a real unprivileged `headscale v0.29.9` server on `127.0.0.1` with embedded DERP and no external relay list. They test interactive sign-in link (`STATE_NEEDS_ADMIN`), auth keys, `0700`/`0600` state permissions, secret redaction, dedicated-node isolation, TCP forwarding, refusal before `SetGatewayToken`, forged/forwarding header stripping, tagged devices, live peer removal, `TS_CONTROL_URL` ignoring, several apps on one node and a taken port, Tailscale Services (`untagged_service_host` refusal, tagged `ListenService` registration of multiple distinct Service names, duplicate name refusal, loopback `AllowOnlySameProcess` + single PROXY v2 header + double-WhoIs pipeline, `WhoIsLocal` loopback validation, spoofed sender rejection, and smuggled second PROXY header rejection), Headscale `shared_outside` refusal + server-pinned realm + `must_match` + visitor-address header rejection + live node deletion + rebuilding the Headscale server on the same URL, and PROXY protocol v1/v2 validation.
- Measured memory with `tsnet` nodes connected to `testcontrol` + local DERP/STUN on Linux amd64 (`TestTSNetMemory1_5_10Nodes`, `-tags ts_omit_logtail`): baseline `0` nodes = `1.4 MiB` HeapAlloc / `2.5 MiB` HeapInuse / `44.6 MiB` VmRSS; `1` node = `8.0 MiB` HeapAlloc / `10.9 MiB` HeapInuse / `65.2 MiB` VmRSS; `5` nodes = `34.3 MiB` HeapAlloc / `43.2 MiB` HeapInuse / `113.9 MiB` VmRSS; `10` nodes = `63.6 MiB` HeapAlloc / `79.6 MiB` HeapInuse / `170.7 MiB` VmRSS (~6.2 MiB HeapAlloc / ~11.7 MiB VmRSS per extra node; under `-race`, `10` nodes = `66.1 MiB` HeapAlloc / `607.0 MiB` VmRSS).
- `providers/pangolin/provider` passes `sdk/remoteaccess/conformance` with `conformance.Guests` (exercising both `AUDIENCE_PRIVATE_NETWORK` and `AUDIENCE_INTERNET`, open HTTP/WebSocket and TCP connection teardown, and failed-stop port holding) and tests Newt `< 1.19.0` rejection, distinct per-publication loopback ports, public-resource downgrade to `NAME_ONLY`, IdP `sub`/`oid` vs mutable-email downgrade, shared-port refusal, and live uncached API re-verification on `IdentifyPeer`.
- `providers/netbird/provider` passes `sdk/remoteaccess/conformance` with `conformance.Guests` both with a read-only API token (against a local `httptest.Server` exercising `/api/peers`, `/api/routes`, `/api/networks/routers`, and `/api/users`) and without an API token (`DEVICE_KEY` mode), and tests Danger 1 realm/management-URL pinning, per-app peer isolation and `Expose` internet URLs, Danger 3 self-hosted confirmation and NFKC `@`/email/name checks, Danger 8 routing-peer exclusion across both `/api/routes` and `/api/networks/routers`, Danger 9 exact-IP/FQDN/expired-token non-fallback and TOCTOU races, secret redaction, `0700`/`0600` state permissions, and gateway header stripping.
- Step 5 remote access is done when someone outside the home opens one shared app over Tailscale, signs in without a password and cannot reach anything else, and a Headscale client reaches acasa over a private tailnet.

## Not yet

ACME TLS certificates (cannot be issued by `testcontrol`), live Tailscale Service VIP routing/approval (only `ListenService` registration and the loopback `AllowOnlySameProcess` + PROXY v2 + double-`WhoIs` pipeline are tested; `testcontrol` does not route VIP Services), real Tailscale account share links, real-world arm64 runtime, live Newt/Pangolin API wiring for `providers/pangolin`, live NetBird management-server/Expose integration testing (not run against a real NetBird server yet), the `internal/plugins` loader and a list of plugins do not exist or remain untested yet. Signing in without a password, sharing one app outside the household, and a test with a real Tailscale account are missing too. The Headscale control server isn't started, because [apps](apps.md) can't run yet. `acasa-provider-pangolin` currently requires `--fake` until its live backend is wired. `acasa-provider-wireguard` has only been tested in-process on one computer (never with a real phone, across an external router port, or benchmarked on arm64).
