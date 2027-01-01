---
name: unslop
description: Strip AI-sounding filler, puffery and repetition from acasa docs, design notes, commit messages and review summaries while keeping every fact, path, command and uncertainty intact.
---

# Plain writing

Write like a careful engineer talking to another engineer. Accuracy beats style.

## Keep exact

- Never change technical claims, limits, file paths, commands, API names, error codes, log excerpts or statements of what was not tested.
- Never invent confidence, benchmarks, user opinions or observations that did not happen.
- Do not apply this skill to source code, generated files, quoted logs or machine-readable contracts.

## How to edit

1. Read [references/patterns.md](references/patterns.md).
2. Cut filler openings, hype adjectives, throat-clearing and sentences that repeat the diff or heading.
3. Replace vague phrases ("improves reliability", "enhances UX") with the concrete mechanism, limit or failure mode.
4. Prefer short sentences, active voice and consistent names (use the exact program, package or doc name every time).
5. Keep hedges that express real limits ("untested on arm64", "fake mode only").
6. Read the final text once as the reader (owner, reviewer or another agent) and cut anything that still feels templated or inflated.
