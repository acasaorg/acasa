# Passkeys and plan-bound admin step-up verification

Status: replaced by the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md), which choose the library go-webauthn · 24 December 2026 · Risk: Red · Architecture: [accounts.md](../architecture/accounts.md)

## Problem

acasa supports passkeys wherever HTTPS is valid, both for everyday sign-in and for admin step-up confirmation in `acasa-hostd` (where a passkey signs one specific plan so even a compromised `acasad` cannot reuse the proof for another action). Passkeys also belong to one exact HTTPS address (a passkey created on a Tailscale domain does not work on a home domain), and must protect against replay, cross-origin/cross-ceremony misuse, missing user verification, small-order keys, challenge-pool starvation, and cloned authenticators without introducing heavy external dependencies.

## Options

1. **Pull in a large third-party WebAuthn server library for both `acasad` and `acasa-hostd`.** Adds transitive dependencies and CBOR/attestation surface area inside the Red-risk root boundary (`acasa-hostd`).
2. **Implement a small, stdlib-only WebAuthn assertion & plan-signing verifier in `internal/accounts/passkey`.** Zero new external dependencies, validates ES256 (P-256) and EdDSA (Ed25519) directly with Go's standard library, enforces strict HTTPS-only per-address RP-ID/origin binding, isolates admin step-up challenges from sign-in traffic, and generates single-use plan-digest-bound step-up challenges matching `acasa-hostd`'s 5-minute single-attempt plan rules.

## Decision

Choose option 2 (`internal/accounts/passkey`).

- **Strict HTTPS-only, per-address binding:** `ValidateRPID` and `ValidateOrigin` accept only canonical lowercase ASCII (A-label punycode) HTTPS DNS origins with exact `host == rpID` (no subdomains, no plain HTTP, no IP literals including hex/mixed-radix forms, no `.local`/`.arpa`/`.onion`/`.alt`, no userinfo, no `+`/leading-zero ports, no `:443`). `CheckOriginPasskeys` tells the UI which passkeys work on the current address and which belong to another address.
- **Isolated, single-use, typed verification:** Sign-in challenges use a per-account capped pool (`MaxSignInChallengesPerAccount = 8` with per-account oldest eviction), completely isolated from the 16-slot admin step-up pool (`MaxPendingStepUpChallenges = 16`, at most one active challenge per `planID`). Callers use typed `VerifySignIn` and `VerifyStepUpPlan` so cross-ceremony and cross-plan substitution fail closed and immediately burn the challenge on the first attempt.
- **Cryptographic & structural assertion checks:** Rejects non-canonical base64url credential IDs, off-curve P-256 keys, and non-canonical or small-order Ed25519 keys (proving `[8]A != O` on Edwards25519). Parses `clientDataJSON` recursively in `O(N)` time with exact case-sensitive keys, rejecting duplicate/case-folded keys at all depths, `crossOrigin != false`, `topOrigin`, and unsupported `tokenBinding`. Checks `authenticatorData` `rpIdHash`, `UP`/`UV`, `AT == 0`, exact 37-byte length when `ED == 0`, `BS => BE`, `BE` constancy, and strictly increasing `signCount` when counters are active. Callers requiring crash-safe `signCount` monotonicity flush `Snapshot()` to disk before committing the verified action.
