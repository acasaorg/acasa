# Held back

Everything acasa uses is on its latest stable version, except what is listed here. An entry says why, what ends it, and when somebody last looked. Look at every entry again within 60 days; `docs/held_back_test.go` enforces this in `make check`.

## Not on the latest version

| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| `typescript` 6.0.3 in `web/client-generator` (latest is 7.1.2) | `@hey-api/openapi-ts` 0.99.0 crashes on TypeScript 7, although it allows it. Only this tool gets TypeScript 6. The app uses 7 | `@hey-api/openapi-ts` runs on TypeScript 7 | 2026-12-23 |
| `cross-spawn` 7.1.2 and `js-yaml` 4.3.3, forced in `web/package.json` together with `semver` 7.8.6 | `@hey-api/openapi-ts` 0.99.0 pins older versions with known vulnerabilities. These are the newest fixed ones in the major version that it needs. Only the generator uses them, never the server or the web interface | `@hey-api/openapi-ts` moves to fixed versions. Then remove the overrides | 2026-12-23 |
| `gvisor.dev/gvisor` of May 2025 in `providers/wireguard` | The newest `wireguard-go`, of October 2026, doesn't compile with a newer one. `osv-scanner` knows no vulnerability in it | `wireguard-go` moves to a newer one. The two always update together | 2026-12-24 |
| `github.com/compose-spec/compose-go/v2` 2.17.0 (latest is 2.18.0) | It must match the version inside the bundled Compose 5.8.1, so that both read files the same way. See [spike 1](design/2026-12-24-one-binary-and-compose.md) | The bundled Compose moves to a newer one. The two always update together | 2026-12-25 |
| `github.com/cloudflare/circl` replaced by `codeberg.org/cunicu/circl` (August 2023) in `providers/netbird` | Required by `github.com/netbirdio/netbird` 0.86.1's own `go.mod` replace for `go-rosenpass` (Go does not inherit `replace` directives from dependencies) | NetBird removes its `circl` replace directive | 2026-12-29 |
| `golang.org/x/crypto` 0.59.0 (latest is 0.62.0) in `providers/netbird` | `github.com/netbirdio/netbird` 0.86.1 calls `nacl/box.Precompute` with a zero key in `encryption.init()`; `golang.org/x/crypto` 0.60.0+ panics on low-order keys. Only `providers/netbird` pins 0.59.0 (outside `go.work`); the rest of acasa stays on 0.62.0 | NetBird updates `encryption/encryption.go` for `x/crypto` 0.60+ | 2026-12-29 |

## No release for a year

A package like this needs a decision: replace it, or record why it is finished and not abandoned.

| What | Last release | Decision | Last reviewed |
| --- | --- | --- | --- |
| `babel-plugin-react-compiler` 1.0.0 | October 2025 | Keep. It is React's own stable release. The faster version built into the Vite plugin is still experimental | 2026-12-23 |
| uPlot 1.6 (not used yet) | March 2025 | Use it through one chart component only. It is very small and fast. Replace it when a maintained library matches its speed and size | 2026-12-23 |
| xterm.js 6 (not used yet) | December 2025 | Decide when the terminal is built | 2026-12-23 |
| CodeMirror 6 (not used yet) | June 2025, for the `codemirror` package | Decide when the editor is built | 2026-12-23 |
