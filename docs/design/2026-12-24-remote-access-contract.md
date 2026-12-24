# Remote access contract, on paper

Status: paper part done, trial with Tailscale open · 24 December 2026 · [Spike 3](https://github.com/acasaorg/acasa/issues/7)

## Problem

acasa wants one contract for every remote access provider. Tailscale is built first, and a contract shaped like Tailscale would be wrong forever. So this note describes how Pangolin, NetBird and WireGuard would fill in every call of the planned contract, before any code.

Read for this: the source of `tsnet` (Tailscale 1.106.7) and of `client/embed` (NetBird 0.85.2), the docs of Pangolin (1.28.3) and NetBird, the source of Pangolin's proxy plugin Badger, and Silo's `network_access_provider.v1`. Nothing was run yet.

**Corrected later the same day** in [more remote access providers](2026-12-24-more-remote-access-providers.md): WireGuard needs no root and can share single apps, NetBird can name the person with an API token, and Pangolin's ID is trusted only on private resources and under conditions.

## What each provider can do

| Call | Tailscale (`tsnet`) | Pangolin (Newt and its API) | NetBird (`client/embed`) | WireGuard (kernel) |
| --- | --- | --- | --- | --- |
| `Connect` | Sign-in link, or an auth key | Address of the Pangolin server, site ID and secret, plus an API key to manage resources. No sign-in link | Setup key or token, and the management address | Nothing to sign in to. Needs a public address and an open UDP port |
| `Disconnect` | Close the node | Stop Newt | `Stop` | Remove the interface |
| `Status` | State, names, addresses | Newt's connection, resources from the API | `Status` | Interface, last handshake per device |
| `Publish` HTTP | One node per app, `ListenTLS` | One resource per app, public or private, through the API | One node per app, or `Expose`, which makes a **public** address on NetBird's proxy | No publishing. A device reaches the plugin's proxy on the WireGuard address, and the gateway decides about each app |
| `Publish` TCP | `Listen` | TCP resource | `ListenTCP`, or `Expose` | Same as HTTP |
| HTTPS | Certificate from Tailscale, for the node's name | Certificate from Pangolin, on the user's domain | From NetBird's proxy with `Expose`. None for a plain node | None. acasa's own certificate |
| Who is calling | Address of the caller, then WhoIs | Headers (`Remote-User-Id`, `Remote-User`, `Remote-Email`), set by Pangolin when the person signed in | Address of the caller, then `IdentityForIP` | A small proxy on the WireGuard address, run by the plugin, sees the address of the caller, then the key of the device |
| What identifies the person | A permanent user ID | `Remote-User-Id`, probably. `Remote-User` is the username. The docs don't promise that the ID never changes | **No user at all.** Only the device's public key and name. NetBird's proxy adds an email or a device name, and says not to treat it as permanent | The device's public key |

## What doesn't fit the plan

**1. The caller isn't always a network address.** The plan says that the provider passes on the caller's address, and `IdentifyPeer` looks it up. With Pangolin, every request comes from the same tunnel address, and the person is in the headers.

→ The provider passes on an **opaque reference** instead. It decides what the reference means: an address for Tailscale, NetBird and WireGuard, a short-lived entry for Pangolin. acasa only hands it back to `IdentifyPeer`.

**2. Some providers know the device, not the person.** Our rule is that people are matched by a permanent user ID. NetBird and WireGuard have none to give.

→ `IdentifyPeer` says **what kind** of identity it returns: a permanent user, a device, or a name that can change. Only the first may be matched automatically. A device is linked to a person by hand, once. A changing name never signs anybody in, it is only shown.

**3. Publishing takes time and may need a person.** A new Tailscale node may wait for approval. A certificate takes seconds to minutes.

→ `Publish` returns at once. Each published app has its own state, such as waiting for approval, with a link for the admin, or an error.

**4. "Published" can mean public to the internet.** Pangolin's public resources and NetBird's `Expose` do that. Tailscale's nodes don't.

→ `Publish` says who should reach the app: people in the private network, or anybody. A provider that can't do what was asked refuses. It never chooses the wider one by itself.

**5. A relay hides the person.** A device that forwards other people's traffic looks like its owner. Silo leaves the caller out when a request already carries forwarding headers, and for devices that route for others.

→ The same rule becomes part of the contract. It holds for headers from a proxy *before* the provider. Headers that Pangolin itself sets are the identity.

**6. WireGuard can't share a single app.** A device reaches the whole server address. Nothing stands in the path that could add who is calling, so the plugin runs a small proxy on that address.

→ A capability says so. The gateway can still limit a device to certain apps, because it knows the device. The interface must not promise more than that.

**7. Headers can be forged from inside.** Badger removes `Remote-*` headers that a visitor sends, but only on its own path. An app container that reaches the provider's local listener could send them itself.

→ Only Newt may reach that listener. The provider has to make sure of it, for example with a network of its own, and doesn't start publishing when it can't.

**8. The provider needs a secret from acasa.** It proves that a request really came through the provider. Silo's plugins fetch theirs from the host at every start.

→ `SetGatewayToken`. `acasad` makes a new token for each provider whenever it starts or reconnects, and both sides keep it only in memory. The provider forwards nothing until it has one.

## The contract that follows

```proto
syntax = "proto3";

package remote_access.v1alpha1;

service RemoteAccessProvider {
  // What this provider can do. Never changes while it runs.
  rpc GetCapabilities(GetCapabilitiesRequest) returns (GetCapabilitiesResponse);

  // The first call after every new connection from acasad. Replaces the token before it.
  rpc SetGatewayToken(SetGatewayTokenRequest) returns (SetGatewayTokenResponse);

  // Connect returns at once. Progress arrives through WatchStatus.
  rpc Connect(ConnectRequest) returns (ConnectResponse);
  rpc Disconnect(DisconnectRequest) returns (DisconnectResponse);
  // Sends the whole current status first, then again after every change.
  rpc WatchStatus(WatchStatusRequest) returns (stream WatchStatusResponse);

  // Publish with the same ID again changes that publication.
  rpc Publish(PublishRequest) returns (PublishResponse);
  rpc Unpublish(UnpublishRequest) returns (UnpublishResponse);

  rpc IdentifyPeer(IdentifyPeerRequest) returns (IdentifyPeerResponse);
}

enum Audience {
  AUDIENCE_UNSPECIFIED = 0;     // refused
  AUDIENCE_PRIVATE_NETWORK = 1; // only people whom the provider lets in
  AUDIENCE_INTERNET = 2;        // anybody with the address
}

enum Protocol {
  PROTOCOL_UNSPECIFIED = 0;
  PROTOCOL_HTTP = 1;
  PROTOCOL_TCP = 2;
}

enum IdentityKind {
  IDENTITY_KIND_UNSPECIFIED = 0; // counts as none
  IDENTITY_KIND_NONE = 1;      // unknown, or hidden behind a relay
  IDENTITY_KIND_USER = 2;      // subject is a permanent user ID
  IDENTITY_KIND_DEVICE = 3;    // subject is a permanent device ID
  IDENTITY_KIND_NAME_ONLY = 4; // only display values. Never sign in with it
}

enum State {
  STATE_UNSPECIFIED = 0;
  STATE_OFF = 1;
  STATE_WORKING = 2;
  STATE_NEEDS_ADMIN = 3; // action_url says where
  STATE_READY = 4;
  STATE_FAILED = 5;
}

message GetCapabilitiesRequest {}
message GetCapabilitiesResponse {
  string provider = 1;                 // "tailscale"
  bool shares_single_apps = 2;         // false for WireGuard
  bool provides_https = 3;
  repeated Audience audiences = 4;
  repeated Protocol protocols = 5;
  IdentityKind best_identity = 6;
  string settings_schema = 7;          // JSON Schema for the settings form
}

message SetGatewayTokenRequest {
  string token = 1;                    // secret. Never logged, never on disk
}
message SetGatewayTokenResponse {}

message ConnectRequest {
  string settings = 1;                 // JSON that fits settings_schema. Holds secrets, never logged
}
message ConnectResponse {}
message DisconnectRequest {}
message DisconnectResponse {}

message WatchStatusRequest {}
message WatchStatusResponse {
  State state = 1;
  string action_url = 2;               // secret. Never logged
  string error_code = 3;               // a code, never a sentence
  repeated Publication publications = 4;
}

message Publication {
  string id = 1;
  State state = 2;
  repeated string urls = 3;
  string action_url = 4;
  string error_code = 5;
}

message PublishRequest {
  string id = 1;                       // chosen by acasad, never reused
  string name = 2;                     // wanted name, such as "photos"
  Protocol protocol = 3;
  uint32 port = 4;                     // outside port. 0 means the usual one
  string target = 5;                   // Unix socket of the acasad gateway
  Audience audience = 6;
}
message PublishResponse {}
message UnpublishRequest { string id = 1; }
message UnpublishResponse {}

message IdentifyPeerRequest {
  string publication_id = 1;
  string peer_ref = 2;                 // from the request, unchanged
}
message IdentifyPeerResponse {
  IdentityKind kind = 1;
  string subject = 2;
  string display_name = 3;
  string email = 4;                    // to show, never to match
}
```

**What a provider does with each request.** It removes any `X-Acasa-*` header that came from outside, adds the secret token and the reference to the caller, and forwards the request to the gateway. `acasad` accepts the reference only together with the token of that provider, and removes both before the request reaches an app.

**For TCP there are no headers.** So a TCP app gets no identity through acasa, and the gateway can't check who is calling. Private publishing is then the only protection, and the interface has to say so.

## Decision

Build the Tailscale provider on this contract. It stays `v1alpha1` until Pangolin runs on it too.

## Still open

- Does Pangolin's `Remote-User-Id` stay the same when a person is renamed, and is it never given to somebody else? Until that is tested, it counts as a name only. `Remote-User`, the username, always does.
- Tailscale also has *Services*, which let one node offer several names. They need a tagged node and approval by an admin. If that works for a household, it could replace one node per app and save memory. Try it next to separate nodes.
- The trial: one app through `tsnet`, isolation, HTTPS, WhoIs, an existing `tailscaled`, and memory for 1, 5 and 10 nodes. It needs a Tailscale account and a test VM.
