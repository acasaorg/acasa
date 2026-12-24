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

**Tailscale Services** give each app a name and an address of its own without a node of its own, so they should save memory. They have a price:

- The acasa node must have a tag. A node that belongs to a person is refused.
- An admin of the network defines each Service in Tailscale's console and approves the server once, or writes a rule that approves it.
- Sharing with people from outside is described for machines only. So we assume that a Service can't be shared, until somebody has tried it.

So a Service is a choice for the household, off by default. An app shared with somebody outside keeps its own node, as [already decided](../architecture/remote-access.md).

**Headscale** is reached by the same program, because `tsnet` accepts the address of another control server. Its [list of features](https://github.com/juanfont/headscale/blob/v0.29.9/docs/about/features.md) says that Serve and Funnel are missing. Services build on Serve. Its source answers the request for a certificate with "not implemented". The list doesn't mention sharing with another network, and we didn't find it.

**WireGuard needs no root after all.** The first note planned a network interface in the kernel. `wireguard-go` has a network stack of its own, inside the program. Then the plugin only needs one UDP port, and a device in the tunnel can reach nothing but the addresses that the plugin answers on. That also allows single apps: each gets an address in the tunnel, and `acasad` tells the plugin which device may use it (`SetDevices`). The price is speed, which has to be measured.

## Who is calling

| Provider | What we get | Kind | Signing in |
| --- | --- | --- | --- |
| **Tailscale** | User ID from WhoIs, also through a Service | Permanent user | By itself |
| **Headscale** | User ID from WhoIs | Permanent user, on that one server | By itself, see danger 1 |
| **NetBird**, with an API token that may only read | `user_id` of the person who enrolled the device | Permanent user, if danger 3 is ruled out. A device, if nobody enrolled it | By itself |
| **NetBird**, without a token | Public key of the device | Device | An admin links the device once |
| **Pangolin**, private resource | `Remote-User-Id`, set by Newt from the address in the tunnel | Permanent user, if danger 3 is ruled out. Otherwise a name | By itself |
| **Pangolin**, public resource | The same header, but see danger 2 | Name only | Password or passkey |
| **WireGuard** | Public key of the device | Device | After the link is confirmed, see below |

**Plain WireGuard never knows a person.** Whoever holds the device, or a copy of its QR code, is that person for acasa. The admin who adds a device sees its QR code too. So adding one only lets it into the network. It signs in as a person after the usual rules for linking: whoever has a password confirms the link with it, and only an admin can link a device to their own admin account.

"By itself" still means: only after an admin has turned it on, and by the rules in [network-identity.md](../architecture/network-identity.md).

**For every provider:**

- A publication for the internet never gives an identity that signs in.
- An empty or zero ID is no identity. Otherwise all devices without an owner would be one person.
- When the provider can't check something, there is no identity.

## Dangers found

**1. Headscale can give an old number to a new person.** Its user IDs count up from 1. Whoever sets up the server again, or points acasa at another one, has a new user 1. A restored backup of the server also turns the counter back.

→ Every identity has a **realm**: the network it is valid in. Identities of another realm sign nobody in, until an admin confirms that it is the same network.

| Provider | Realm |
| --- | --- |
| Tailscale | Fixed, because its IDs are valid everywhere |
| Headscale | Address and public key of the server, and the registration of acasa's own node. Renewing an expired key is not a new registration |
| NetBird | Management address, and the public key of acasa's own peer |
| Pangolin | Address of the server, and the organization |
| WireGuard | The server's public key |

A node for a shared app gives identities only while it is connected to the same server as acasa's own node. For Headscale, the provider also sends the login name as `must_match`. `acasad` keeps it when the identity is linked. When the same ID arrives with another one, nobody is signed in until an admin confirms it. That is a rule for every provider, so `acasad` needs no code for Headscale.

**2. A link can carry somebody else's name in Pangolin.** On a public resource, a visitor with a [shareable link](https://docs.pangolin.net/manage/access-control/forwarded-headers) or an API key arrives with the user ID of the account that the link or key belongs to. The request looks the same as after a real sign-in. A friend with a link from the admin would be offered "Continue as" the admin.

→ On a public resource, the identity is a name only. Both kinds come through the same Newt with the same headers, so the provider tells them apart by the port: each publication has a random one of its own. Through the API it checks that only the expected private HTTP resource points there, and gives no identity otherwise. Newt older than 1.19.0 is refused, because it doesn't set these headers itself.

**3. An account can pass to another person in Pangolin and NetBird.** In Pangolin, the ID is random and never changes. But when people sign in through an identity service, Pangolin finds the account by a value from there. That can be an email address or a username, which somebody else can get later. A NetBird server of one's own can even use such a value as the ID itself.

→ In Pangolin, the ID counts as permanent only for accounts of Pangolin itself, and for services that it recognizes by an unchanging value such as `sub` or `oid`. The provider asks the API. If it can't tell, the identity is a name only.

→ NetBird's API doesn't say which value it uses. So with a server of one's own, an admin has to confirm that it is `sub` or `oid`. Until then, devices are linked by hand. An ID that contains `@`, or is the same as the person's email address or name, never counts as permanent.

**4. The last step is a local port.** Newt can forward only to an address with a port, and `tsnet` hands over the traffic of a Service on `localhost`. Any program on the server could connect there and claim to be anybody. So could an app with the [network of the host](../architecture/root-boundary.md).

→ Before it reads anything from a new connection, the provider looks up who opened it:

- It listens on the loopback address only.
- In `/proc/net/tcp` and `tcp6` it looks for the one line whose **local** address is the caller's, whose remote address is our port, and whose state is `ESTABLISHED`. The line for our own end proves nothing. IPv4 addresses written as IPv6 are converted first.
- The socket of that line must be open in the plugin's own process, or in the Newt that it started. The Linux user alone is no proof, because a container can run under the same number.
- No line, or more than one, means that the connection is refused.

**5. In a Service, the visitor could write the sender's address.** `tsnet` puts it in front of the connection (PROXY protocol) only when asked to, and only in TCP mode. If that fails, it forwards without it. Then the first bytes are the visitor's own.

→ Use TCP mode with the version set, and read exactly one such line. Then ask WhoIs both about that address and about the local connection itself. Only if both name the same device is there an identity.

**6. The control server decides who is who.** `tsnet` takes another server from the variable `TS_CONTROL_URL`, and an existing `tailscaled` may belong to a Headscale server. Its numbers would count as Tailscale's.

→ The `tailscale` provider sets Tailscale's address itself and checks the one in use. Any other gives no identity. An existing `tailscaled` runs as root, so it can't pass the check of danger 4. So acasa detects it and shows it, but publishes nothing through it for now.

**7. Tagged devices share one user.** WhoIs names a user for them too, and in Headscale it is the same for all of them.

→ Tailscale and Headscale look at the tags of the device, not at the user. A tagged device has no identity.

**8. A device can speak for others.** A NetBird routing peer can hide the devices behind it, like a subnet router in Tailscale. We found no reliable way to see that in the NetBird library.

→ With an API token, the provider looks it up, and such a peer has no identity. Without one, the interface tells the admin never to link a device that forwards the traffic of others.

**9. An address can change hands.** NetBird's API finds a device by its address, and also returns addresses that only contain it. Newt keeps a list of addresses that can be out of date.

→ With NetBird, the provider takes the key from its own connection, wants exactly one device with exactly this address, and compares its full name. With Pangolin, it asks the API whether the client at this address still belongs to this user and may still use the resource. That happens each time `acasad` asks again, so that a session really ends when somebody loses access. An answer is kept only for the requests in between, never for this repeated question. An error or an expired token means no identity, never a step back to linking by device.

**10. One user for the whole family.** In Headscale it is common to put all devices under one user. Then acasa sees one person.

→ The interface says so before the admin turns signing in on.

**11. A user of the network reaches more than one app.** With Headscale, NetBird and Pangolin, somebody from outside gets a user in the whole network. What else they reach there depends on the rules of that network, not on acasa.

→ The interface says so when an app is shared.

## What changes in the contract

Additions to `remote_access.v1alpha1`:

```proto
service RemoteAccessProvider {
  // ...
  // Only for providers with manages_devices. Makes a key and saves nothing.
  rpc MakeDevice(MakeDeviceRequest) returns (MakeDeviceResponse);
  // The whole list, after every connection from acasad and every change.
  // Before the first call, nobody is let in. A list with the same key or number
  // twice is refused. Cuts off whoever is no longer in it before it returns.
  rpc SetDevices(SetDevicesRequest) returns (SetDevicesResponse);
}

message GetCapabilitiesResponse {
  // ...
  bool manages_devices = 8; // WireGuard
}

message WatchStatusResponse {
  // ...
  string realm = 5; // of the network that is connected now
}

message PublishRequest {
  // ...
  // Somebody outside the household's network gets access. Tailscale then uses a
  // node of its own instead of a Service.
  bool shared_outside = 7;
}

message IdentifyPeerResponse {
  // ...
  string realm = 5; // where the subject is valid. Empty counts as no identity
  // If set, it has to be the same as when the identity was linked. Otherwise
  // nobody is signed in until an admin confirms.
  string must_match = 6;
}

message MakeDeviceRequest {
  uint32 number = 1; // its address, chosen by acasad. Never given to another device
}
message MakeDeviceResponse {
  string subject = 1;  // the public key
  string settings = 2; // text of the QR code. Secret, never logged or saved
}

message SetDevicesRequest { repeated Device devices = 1; }
message SetDevicesResponse {}
message Device {
  string subject = 1;
  uint32 number = 2;
  repeated string publication_ids = 3; // what it may reach, also over TCP. Empty means nothing
}
```

**Headscale is a provider with its own name,** `headscale`, from the same program as `tailscale`. Capabilities never change while a provider runs, and the two differ in HTTPS and sharing. A name of its own also keeps their identities apart.

**WireGuard now says** that it shares single apps. `acasad` keeps the list of devices. Removing a device closes its connections and deletes its link to the person. After a backup is restored, removed devices would come back, so nobody is let in until an admin has confirmed the list.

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
- Does WhoIs name the right person behind a Service, by the sender's address and by the local connection? The source says so.
- How fast is WireGuard inside the program, on a small ARM server?
- Does `Remote-User-Id` stay the same after a person is renamed in Pangolin? The source says so for the ID. Danger 3 is about who holds it.
- How can acasa publish through an existing `tailscaled` safely? Until then, it runs a node of its own beside it.

Each needs an account or a test server, except the speed.
