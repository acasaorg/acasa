# Guided Onboarding and Sign-In Experience

Status: built, see [accounts.md](../architecture/accounts.md) · 30 December 2026 · Risk: Green

What a new owner sees from the setup code to the home page, and how everybody signs in.

## Rules

- **Never block local setup on internet or HTTPS.** A server on a plain home network must complete onboarding cleanly while telling the owner honestly what plain HTTP means.
- **Zero fake data or skipped security checks.** Claiming the server still validates the one-time setup code through `POST /api/v1/setup` and enforces the full password policy.
- **Every step works by keyboard and at phone width.**

## How it works

Claiming the server and signing in have a page of their own, before anything else of acasa is loaded. Steps 2 and 3 are a card on the home page, which can be skipped. Each says which step it is.

### 1. Claim Server (when `setup.state === "waiting"`)
- The name of acasa and one sentence of welcome.
- **Setup code**, with a line that says who showed it: the installer or the reset command.
- **Owner username** and **password** fields with a clear message when something is wrong.
- Submitting calls `POST /api/v1/setup` (which also creates the owner's session cookie).
- Upon claiming, the owner sees steps 2 and 3 on the home page. `onboarding_completed` in the preferences of the account keeps them away once they are finished or skipped.

### 2. Connection & HTTPS Posture
- Reads `GET /api/v1/system/https`.
- Shows whether the current connection is already encrypted (`request_secure`) or plain HTTP on the local network (`show_plain_http_warning`).
- Clearly explains in plain language:
  - What plain HTTP means on a home network (passwords are readable on local Wi-Fi, passkeys and PWA install require HTTPS).
  - The available ways to enable browser-trusted HTTPS (`tailscale`, `remote_provider`, `custom_domain`).
- Lets the owner continue immediately without blocking first use.

### 3. Your Server Is Ready (Addresses & Next Steps)
- Reads `GET /api/v1/network` and `GET /api/v1/system/https` to display the server's live **LAN IP(s)** and **mDNS `.local` address** with 1-click copy buttons.
- Displays a quiet, optional quick-start checklist linking directly to:
  - **Review storage & disks** (`/storage`)
  - **Review server settings** (`/settings`)
  - **Configure alert channels** (`/settings/notifications`)

### Sign-In & First Password
- **Sign-in (`setup.state === "ready" | "damaged"`):** Username and password, damaged-admin recovery instructions (`sudo acasa admin reset`) when needed, and a subtle plain-HTTP notice when `show_plain_http_warning` is true.
- **First password (`must_change_password`):** A page for new members, who choose their own password.

## Why this way

First impressions define whether a home server feels calm and trustworthy or intimidating. Surfacing HTTPS posture and reachable addresses right after claiming prevents the two most common homelab questions ("Why does my browser say Not Secure?" and "What address do I bookmark?") without slowing down power users who want to skip straight to Home.
