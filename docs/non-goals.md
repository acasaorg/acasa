# Non-goals

What acasa will never do, and why. Things that are only postponed are in [v1-scope.md](architecture/v1-scope.md).

| acasa will never | Because |
| --- | --- |
| Track its users | It is your home. "Usage statistics" means CPU, memory, disk and network per app and for the server, shown to you. acasa sends no telemetry |
| Create Btrfs RAID 5 or 6 | Its developers advise against using it in production |
| Accept a "run any command" request in `acasa-hostd` | `acasa-hostd` is root. A request like that would turn any bug in the network-facing part into full control of the server. See [root-boundary.md](architecture/root-boundary.md) |
| Build its own photo server | Immich, from the app catalogue, does this job |
