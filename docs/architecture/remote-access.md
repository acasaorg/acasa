# Remote access

Status: Partial · Step 5 · Risk: Yellow · Code: internal/network, providers, sdk

Reaching acasa and single apps from outside the home. Built on a contract that fits any provider, with Tailscale first.

Working today: `sdk/proto/remote_access/v1alpha1/remote_access.proto` (`RemoteAccessProviderService`, matching `buf` `STANDARD` service-suffix lint) and `sdk/remoteaccess` implement the Apache-2.0 `remote_access.v1alpha1` gRPC contract (`GetCapabilities`, `SetGatewayToken`, `Connect`, `Disconnect`, `WatchStatus`, `Publish`, `Unpublish`, `IdentifyPeer`, `MakeDevice`, `SetDevices`, with `realm`, `must_match`, `shared_outside`, and `manages_devices` from [more remote access providers](../design/2026-12-24-more-remote-access-providers.md)), wire header constants (`X-Acasa-Provider`, `X-Acasa-Gateway-Token`, `X-Acasa-Peer-Ref`, `X-Acasa-Publication-Id`), contract validation helpers, and `/proc/net/tcp{,6}` loopback peer-PID verification (`VerifyLoopbackPeerPID`).

## Rules

- All remote access management in `acasad` talks exclusively to the provider-agnostic gRPC contract, never to provider-specific code directly.
- **The Protobuf package is `remote_access.v1alpha1` until Pangolin also runs on it.** A contract proven by one provider is shaped like that provider, and "contracts only grow" would keep its mistakes forever.
- Every app request goes provider → `acasad` gateway → app, so sign-in and access rules always apply.
- Create a Tailscale node for an app only when that app is shared with someone outside the household.
- **Tailscale Services are a choice for the household,** off by default, because they need a tagged node and an approval in Tailscale's console.
- A provider that receives requests on a local port accepts them only from its own process or one that it started, and checks that for each connection. Otherwise any program on the server could claim to be anybody.
- If the server already runs Tailscale, detect it and say so. acasa runs a node of its own beside it and publishes nothing through the other one, because it couldn't tell who is calling. Never install a second daemon silently.
- We run no relay.

## How it works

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
- **A provider never widens the reach.** If it can't publish to the private network only, it refuses.
- **TCP has no identity.** The gateway can't check who is calling, and the interface says so.

The exact contract is in the [design note](../design/2026-12-24-remote-access-contract.md). What each provider can do, and what changes in the contract for it, is in [a second one](../design/2026-12-24-more-remote-access-providers.md).

A provider is a [plugin](plugins.md): a systemd unit of its own, so it stays connected while `acasad` restarts. Its identity is used for [signing in](network-identity.md).

**Shipping in v1, as a deep integration:**

| Provider | How | Per-app sharing | Identity | Root |
| --- | --- | --- | --- | --- |
| **Tailscale** | `tsnet` library, and an existing `tailscaled` on the host is detected | One Tailscale node per shared app, so sharing Immich does not share the server | Yes, permanent user ID through WhoIs | No |

Each shared app runs its own Tailscale node, which costs memory. The household uses a single acasa node, with a Service for each app if the admin wants that.

**Also in step 5, on the same contract.** The first release doesn't wait for them:

| Provider | Planned integration | Per-app sharing | HTTPS | Identity |
| --- | --- | --- | --- | --- |
| **Headscale** | The Tailscale program, with the address of your own control server | One node per app. No Services, and no sharing with another network | No | Permanent user ID, valid on that server only |
| **WireGuard** | `wireguard-go` inside the plugin, without root. A QR code per device, and an open router port, tested from outside before enabling | One address in the tunnel per app | No | The device, linked to a person |
| **Pangolin** | Newt plus the Pangolin API | One resource per app, private or public | Yes, on your domain | Permanent user ID on private resources, under conditions. Only a name on public ones |
| **NetBird** | `client/embed` library | One peer per app | Only for public apps | Permanent user ID with an API token that may only read, under conditions. Otherwise the device |

Without HTTPS, passkeys and installing the web app don't work, but the tunnel still encrypts everything. See [https.md](https.md).

## When it fails

- **`acasad` restarts:** the provider stays connected.
- **The provider is down or the internet is off:** acasa works at home as before.

## Why this way

Remote access is part of the product, so it can't depend on one company's service. The alternative, building Tailscale directly into `acasad`, would be faster to write and hard to leave.

Confidence in the contract is medium: one provider can't prove a shared contract. Change it if spike 3 or the paper mapping shows a bad fit.

## Tests

- `sdk/remoteaccess` unit and Unix-socket gRPC tests verify `RemoteAccessProviderService`, `StripAcasaHeaders`, `HasExternalForwardingHeaders`, `ValidateCapabilities`, `ValidatePublishRequest`, `ValidateMakeDeviceRequest`, `ValidateSetDevicesRequest`, `CanAutoSignIn` (including `realm`, non-zero ID, and email/name rejection), `VerifyLoopbackPeerPID`, and `[debug_redact = true]` annotations on secret fields.
- Spike 3: publish one app through Tailscale, and verify isolation per app, HTTPS, the permanent user ID and detection of an existing daemon. Measure memory for 1, 5 and 10 nodes.
- `providers/wireguard/tunnel` runs both ends of a WireGuard tunnel in one process. Its tests try to reach an app, a device or a port of the server that isn't allowed, to pose as another device, to disturb its connections, and to go on after being removed.
- Step 5 is done when someone outside the home opens one shared app over Tailscale, signs in without a password and cannot reach anything else.

## Not yet

The provider programs, how `acasad` starts them, and the settings on the web. The WireGuard tunnel in `providers/wireguard/tunnel` works, but no program uses it yet. It ran only between two ends on one computer, never with a phone or on a Raspberry Pi.
