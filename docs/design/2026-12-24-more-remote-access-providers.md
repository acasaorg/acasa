# More remote access providers

Status: agreed as a plan, nothing tried yet · 24 December 2026

## Problem

The owner wants to publish apps through Tailscale Services, and the same for NetBird and Pangolin. Headscale and plain WireGuard come too. Signing in without a password should work with all of them, as far as each one really knows who is calling.

The [first note](2026-12-24-remote-access-contract.md) mapped three of them on paper. This one looks closer, and corrects it in four places.

Read for this, and not run: the source of Tailscale 1.106.7, Headscale 0.29.9, NetBird 0.86.0, Pangolin 1.28.3, Newt 1.22.2 and Badger 1.8.0, and the docs of each on that day.

## Publishing an app

| Provider | For the household | For people outside it | For the internet | HTTPS |
| --- | --- | --- | --- | --- |
| **Tailscale** | A [Service](https://tailscale.com/docs/features/tailscale-services) per app, on one node. Or the acasa node | One node per app, shared by a link | Not offered | Yes |
| **Headscale** | The acasa node | One node per app. They need a user in Headscale | Not possible | **No** |
| **NetBird** | One peer per app, limited by NetBird's groups | They need a user in NetBird | `Expose`, on NetBird's proxy | Only with `Expose` |
| **Pangolin** | A [private resource](https://docs.pangolin.net/manage/resources/private/private-http) per app | They need a user in Pangolin | A public resource | Yes, on the user's domain |
| **WireGuard** | One address in the tunnel per app | A device that an admin adds | Not possible | **No** |

**Tailscale Services** give each app a name and an address of its own without a node of its own, so they save memory. They have a price:

- The acasa node must have a tag. A node that belongs to a person is refused.
- An admin of the network defines each Service in Tailscale's console and approves the server once, or writes a rule that approves it.
- Sharing with people from outside is described for machines only. So we assume that a Service can't be shared, until somebody has tried it.

So a Service is a choice for the household, off by default. An app shared with somebody outside keeps its own node, as [already decided](../architecture/remote-access.md).

**Headscale** is reached by the same program, because `tsnet` accepts the address of another control server. Its [list of features](https://github.com/juanfont/headscale/blob/v0.29.9/docs/about/features.md) says that Serve and Funnel are missing. Services build on Serve. Its source answers the request for a certificate with "not implemented". The list doesn't mention sharing with another network, and we didn't find it.

**WireGuard needs no root after all.** The first note planned a network interface in the kernel. `wireguard-go` has a network stack of its own, inside the program. Then the plugin only needs one UDP port, and a device in the tunnel can reach nothing but the addresses that the plugin answers on. That also allows single apps: each gets an address in the tunnel, and the plugin knows which device may use it. The price is speed, which has to be measured.

## Who is calling

| Provider | What we get | Kind | Signing in |
| --- | --- | --- | --- |
| **Tailscale** | User ID from WhoIs, also through a Service | Permanent user | By itself |
| **Headscale** | User ID from WhoIs | Permanent user, on that one server | By itself, see the first danger |
| **NetBird**, with an API token that may only read | `user_id` of the person who enrolled the device | Permanent user | By itself |
| **NetBird**, without a token | Public key of the device | Device | An admin links the device once |
| **Pangolin**, private resource | `Remote-User-Id`, set by Newt from the address in the tunnel | Permanent user | By itself |
| **Pangolin**, public resource | The same header, but see the second danger | Name only | Password or passkey |
| **WireGuard** | Public key of the device | Device | The admin picks the person when adding the device |

**Plain WireGuard never knows a person.** Whoever holds the device, or a copy of its QR code, is that person for acasa.

"By itself" still means: only after an admin has turned it on, and by the rules in [network-identity.md](../architecture/network-identity.md).

## Dangers found

**1. A rebuilt Headscale gives old numbers to new people.** Its user IDs count up from 1. Whoever sets up the server again, or points acasa at another one, has a new user 1. That person would be signed in as the old one.

→ Every identity also has a **realm**: the network it is valid in. The provider makes a new random realm whenever its node had to register as a new one. Identities of another realm sign nobody in, until an admin confirms that it is the same network. Tailscale's own IDs are valid everywhere, so its realm is fixed. NetBird's realm is its management address with the account, and Pangolin's is its address with the organization.

**2. A link can carry somebody else's name in Pangolin.** On a public resource, a visitor with a [shareable link](https://docs.pangolin.net/manage/access-control/forwarded-headers) or an API key arrives with the user ID of the account that the link or key belongs to. The request looks the same as after a real sign-in. A friend with a link from the admin would be offered "Continue as" the admin.

→ On a public resource, the identity is a name only and never signs anybody in. On a private one it comes from the person's own tunnel, and Newt removes these headers when a visitor sends them.

**3. The last step is a local port.** Newt can forward only to an address with a port, and `tsnet` hands over the traffic of a Service on `localhost`. Any program on the server could connect there and claim to be anybody.

→ The provider accepts a connection on such a port only when the other end belongs to its own Linux user, which the kernel lists in `/proc/net/tcp` and `tcp6`. Newt runs as that user, and each plugin has a user of its own. When this can't be read, the connection is refused.

**4. A device can speak for others.** A NetBird routing peer can hide the devices behind it, like a subnet router in Tailscale. The NetBird library doesn't reliably say which peers do that.

→ With an API token, the provider looks it up, and such a peer has no identity. Without one, the interface tells the admin never to link a device that forwards the traffic of others.

**5. An address can change hands.** NetBird's API finds a device by its address, not by its key.

→ The provider takes the key from its own connection, asks the API for the address, and compares the device's full name. If they differ, there is no identity. It keeps the answer for at most a minute.

**6. One user for the whole family.** In Headscale it is common to put all devices under one user. Then acasa sees one person.

→ The interface says so before the admin turns signing in on.

## What changes in the contract

Three additions to `remote_access.v1alpha1`:

```proto
message PublishRequest {
  // ...
  // Somebody outside the household's network gets access. Tailscale then uses a
  // node of its own instead of a Service.
  bool shared_outside = 7;
}

message IdentifyPeerResponse {
  // ...
  // The network in which the subject is valid. Empty counts as no identity.
  string realm = 5;
}

message WatchStatusResponse {
  // ...
  string realm = 5; // of the network that is connected now
}
```

**Headscale is a provider with its own name,** `headscale`, from the same program as `tailscale`. Capabilities never change while a provider runs, and the two differ in HTTPS and sharing. A name of its own also keeps their identities apart.

**WireGuard now says** that it shares single apps.

## Decision

- Build all five on the one contract, in this order: Tailscale with Headscale, WireGuard, Pangolin, NetBird. WireGuard comes second because it can be tested completely on our own computer, without an account anywhere.
- They move from step 7 to step 5. The first release waits only for Tailscale.
- The contract stays `v1alpha1` until Pangolin runs on it.
- Newt is a separate program under the AGPL. The plugin starts it and never contains its code.

## Rejected

- **Signing in through OpenID Connect at each provider.** It would give a permanent ID for NetBird too, but needs a client registered at the owner's identity service, and an extra page. It can come later as a way of its own.
- **NetBird's own proxy for private apps.** It adds HTTPS, but needs a second server program from NetBird, and passes on only an email address or a name.
- **WireGuard in the kernel.** It is faster, but needs root and opens the whole server address to each device.

## Still open

- Can a Tailscale Service be reached by somebody from outside with whom the machine is shared?
- Does WhoIs name the right person behind a Service? The source says so, with the PROXY protocol.
- How fast is WireGuard inside the program, on a small ARM server?
- Does `Remote-User-Id` really stay the same after a person is renamed in Pangolin? The source says so: it is a random key that no update changes.

Each needs an account or a test server, except the speed.
