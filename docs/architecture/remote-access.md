# Remote access

Status: Planned · Step 5 · Risk: Yellow · Code: internal/network, providers, sdk

Reaching acasa and single apps from outside the home. Built on a contract that fits any provider, with Tailscale first.

## Rules

- All remote access management in `acasad` talks exclusively to the provider-agnostic gRPC contract, never to provider-specific code directly.
- **The Protobuf package is `remote_access.v1alpha1` until Pangolin also runs on it.** A contract proven by one provider is shaped like that provider, and "contracts only grow" would keep its mistakes forever.
- Every app request goes provider → `acasad` gateway → app, so sign-in and access rules always apply.
- Create a Tailscale node for an app only when that app is shared with someone outside the household.
- If the server already runs Tailscale, detect it and offer to integrate cleanly. Never install a second daemon silently.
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

- **The provider passes on an opaque reference to the caller,** not a network address, because Pangolin knows the caller from headers. `acasad` hands it back to `IdentifyPeer`.
- **A provider never widens the reach.** If it can't publish to the private network only, it refuses.
- **TCP has no identity.** The gateway can't check who is calling, and the interface says so.

The exact contract and the paper mapping for Pangolin, NetBird and WireGuard are in the [design note](../design/2026-12-24-remote-access-contract.md).

A provider is a [plugin](plugins.md): a systemd unit of its own, so it stays connected while `acasad` restarts. Its identity is used for [signing in](network-identity.md).

**Shipping in v1, as a deep integration:**

| Provider | How | Per-app sharing | Identity | Root |
| --- | --- | --- | --- | --- |
| **Tailscale** | `tsnet` library, plus detection of an existing `tailscaled` on the host | One Tailscale node per shared app, so sharing Immich does not share the server | Yes, permanent user ID through WhoIs | No |

Each shared app runs its own Tailscale node, which costs memory. The household uses a single acasa node.

**After v1, on the same contract:**

| Provider | Planned integration | Notes |
| --- | --- | --- |
| **Pangolin** | Newt connector plus the Pangolin API | One resource per app. `Remote-User-Id` when signed in to Pangolin. Whether it is permanent must be tested. Only Newt may reach the provider's listener, because these headers can be forged |
| **NetBird** | `client/embed` library or the NetBird client | Its library knows the device, not the person, and its proxy header `X-NetBird-User` holds an email or a name that can change. So a device is linked by hand |
| **WireGuard** | Kernel WireGuard, a QR code per device | Requires root, a small proxy on the WireGuard address, and an open router port, tested from outside before enabling. The device key maps to an account |

## When it fails

- **`acasad` restarts:** the provider stays connected.
- **The provider is down or the internet is off:** acasa works at home as before.

## Why this way

Remote access is part of the product, so it can't depend on one company's service. The alternative, building Tailscale directly into `acasad`, would be faster to write and hard to leave.

Confidence in the contract is medium: one provider can't prove a shared contract. Change it if spike 3 or the paper mapping shows a bad fit.

## Tests

- Spike 3: publish one app through Tailscale, and verify isolation per app, HTTPS, the permanent user ID and detection of an existing daemon. Measure memory for 1, 5 and 10 nodes.
- Step 5 is done when someone outside the home opens one shared app over Tailscale, signs in without a password and cannot reach anything else.

## Not yet

Everything.
