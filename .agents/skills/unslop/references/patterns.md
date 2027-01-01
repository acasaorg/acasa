# Writing patterns to cut

Common AI-writing habits that make docs, design notes and commit messages harder to trust.

| Pattern | Replace with |
| --- | --- |
| Hype adjectives ("seamless", "robust", "cutting-edge", "comprehensive", "enterprise-grade", "game-changing") | The concrete property ("atomic rename", "survives a power cut", "passes `make check`") |
| Filler openings ("In this document we will explore…", "It is important to note that…", "Let's dive into…") | Start directly with the rule, problem or change |
| Empty impact claims ("improves security", "enhances maintainability", "boosts performance") | Name the exact attack blocked, duplication removed or measured number |
| Synonym cycling ("the daemon", "the service", "the root helper", "the backend component" for the same binary) | Use the real name every time (`acasa-hostd`, `acasad`, `acasa-filed`) |
| Restating the diff ("Modified `foo.go` to add helper `bar`") | State what behaviour changed and why |
| Fake certainty ("verified working across all platforms") | Name the exact command, OS or fake mode that actually ran, and what did not run |
| Tripled buzzword lists ("fast, reliable, and scalable") | One concrete fact or limit from the docs |
| Excessive bolding or emoji in docs and commit messages | Plain sentences; bold only when scanning a rule or table |
