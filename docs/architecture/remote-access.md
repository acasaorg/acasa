# Remote access

Status: Planned · Step 5 · Risk: Yellow · Code: internal/network, providers, sdk

Reaching acasa and single apps from outside the home. Built on a contract that fits any provider, with Tailscale first.

## Rules

- All remote access management in `acasad` talks exclusively to the provider-agnostic gRPC contract, never to provider-specific code directly.
- **The Protobuf package is `remote_access.v1alpha1` until Pangolin also runs on it.** A contract proven by one provider is shaped like that provider, and "contracts only grow" would keep its mistakes forever.
- Before writing the contract, describe on paper how Pangolin, NetBird and WireGuard would fill in every call.
- Every app request goes provider → `acasad` gateway → app, so sign-in and access rules always apply.
- Create a Tailscale node for an app only when that app is shared with someone outside the household.
- If the server already runs Tailscale, detect it and offer to integrate cleanly. Never install a second daemon silently.
- We run no relay.

## How it works

```
Capabilities                     declares per-app sharing, HTTPS, identity support, settings JSON Schema
Connect, Disconnect, Status      sign in, sign out, current state and reachable URLs
Publish, Unpublish               expose one app or service, HTTP or TCP
IdentifyPeer                     who owns the device behind this request
```

A provider is a [plugin](plugins.md): a systemd unit of its own, so it stays connected while `acasad` restarts. Its identity is used for [signing in](network-identity.md).

**Shipping in v1, as a deep integration:**

| Provider | How | Per-app sharing | Identity | Root |
| --- | --- | --- | --- | --- |
| **Tailscale** | `tsnet` library, plus detection of an existing `tailscaled` on the host | One Tailscale node per shared app, so sharing Immich does not share the server | Yes, permanent user ID through WhoIs | No |

Each shared app runs its own Tailscale node, which costs memory. The household uses a single acasa node.

**After v1, on the same contract:**

| Provider | Planned integration | Notes |
| --- | --- | --- |
| **Pangolin** | Newt connector plus the Pangolin API | One resource per app. `Remote-User` identity when signed in to Pangolin |
| **NetBird** | `client/embed` library or the NetBird client | Verify permanent user ID against email (`X-NetBird-User`) when implemented |
| **WireGuard** | Kernel WireGuard, a QR code per device | Requires root and an open router port, tested from outside before enabling. The device key maps to an account |

## When it fails

- **`acasad` restarts:** the provider stays connected.
- **The provider is down or the internet is off:** acasa works at home as before.

## Why this way

Remote access is part of the product, so it can't depend on one company's service. The alternative, building Tailscale directly into `acasad`, would be faster to write and hard to leave.

Confidence in the contract is medium: one provider can't prove a shared contract. Change it if spike 3 or the paper mapping shows a bad fit.

## Tests

- Spike 3: publish one app through Tailscale, and verify isolation per app, HTTPS, the permanent user ID and detection of an existing daemon. Measure memory for 1, 5 and 10 nodes.
- Step 5 is done when someone outside the home opens one shared app over Tailscale, is signed in automatically and cannot reach anything else.

## Not yet

Everything.
