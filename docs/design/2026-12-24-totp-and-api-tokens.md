# Authenticator codes (TOTP) and scoped API tokens

Status: the package is built, and nothing uses it · 24 December 2026 · Risk: Red · Architecture: [accounts.md](../architecture/accounts.md)

## Problem

acasa accounts support optional authenticator codes (TOTP) for stronger sign-in and will support scoped API tokens for automation and companion integrations. Both touch Red-risk account security: TOTP must resist code replay, online brute-force guessing during both enrollment and sign-in, unconfirmed lockout, and secret logging; recovery codes must resist offline cracking if `acasa.db` is stolen; API tokens must remain narrowly scoped, fail closed on missing scope, stored only as hashes, revocable immediately, and never accepted as admin step-up proof.

## Options

1. **Pull in a third-party TOTP library and store tokens inline in `internal/accounts`.** Adds an external dependency for ~80 lines of RFC 6238 HMAC-SHA1 and couples token/TOTP logic before the Step 2 SQLite migrations exist.
2. **Implement pure-stdlib RFC 6238 TOTP (with replay protection, exponential lockout, salted 80-bit Crockford recovery codes, and recovery regeneration) and scoped API tokens in `internal/accounts/mfa`.** Zero new dependencies, automatically covered by `internal/accounts` Red-risk PR checks, and directly pluggable into `internal/accounts` and `internal/api` when their migrations and routes land.

## Decision

Choose option 2 (`internal/accounts/mfa`).

- **Two-step TOTP activation with enrollment brute-force cap:** `StartEnrollment` creates an ephemeral 160-bit secret (valid 10 minutes, bounded globally with expired-entry sweeping) that does not activate until `ConfirmEnrollment` verifies a valid 6-digit code. Failed enrollment confirmations are capped at 5 attempts, after which the pending secret is wiped and deleted.
- **Replay & exponential lockout defense:** `VerifyCode` must be invoked **only after** primary credential verification (preserving `accounts.md`'s rule that strangers cannot lock out another person). It evaluates `step-1`, `step`, and `step+1` in constant time, selects the earliest fresh step strictly greater than `lastAcceptedStep`, rejects replayed/older steps, and escalates lockout duration exponentially across consecutive lockouts (1m → 2m → 4m → 8m → 15m → 30m).
- **Salted 80-bit Crockford recovery codes:** Activation and `RegenerateRecoveryCodes` generate 8 single-use 80-bit Crockford base32 codes (`xxxx-xxxx-xxxx-xxxx`), each stored only as `SHA-256("acasa-recovery-v1:" || accountID || ":" || salt16 || ":" || code)` to defeat offline multi-target cracking if `acasa.db` is stolen.
- **Typed credential proof & admin boundary:** `Disable` and `RegenerateRecoveryCodes` require an account-bound `CredentialProof` (never a raw `bool`; for admin accounts, Step 2 wires this proof through `acasa-hostd`).
- **Fail-closed scoped API tokens:** 256-bit random tokens prefixed with `brand.Name`, stored only as SHA-256 hashes, capped per account (32) and globally (10,000), rejecting negative lifetimes and empty/unknown scopes (`Validate` fails closed on `""`), and never eligible for step-up (`IsStepUpEligible() == false`). Callers must enforce account role and app/folder permissions both when minting scopes and on every validated request.
- **Secret redaction:** `Enrollment`, `RecoveryCodes`, and `IssuedAPIToken` keep raw secret material unexported behind explicit getter methods and implement `String`, `GoString`, `LogValue`, `MarshalJSON`, and `MarshalText` to prevent leakage across JSON, text, XML, or structured logs.
