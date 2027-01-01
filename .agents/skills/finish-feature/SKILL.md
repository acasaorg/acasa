---
name: finish-feature
description: Prove that a feature of acasa works before calling it done, and bring the docs up to date. Use when the code of a feature or a fix is written.
---

# Finish a feature

Passing tests show that the parts work. This skill shows that the feature does.

1. Run `make check`, and the slower checks that fit the change: `make race`, `make e2e` or `make vm-test T=<name>`. Never run disk commands or `acasa-hostd` without `--fake` on the developer's computer.
2. Do the "done when" steps of the design note, by hand or with a browser, against real programs. What needs root or disks goes into a virtual machine. Write down each step and what you saw.
3. Cause one failure on purpose, and look at what the user sees and what is left behind.
4. For a red change, get a review from a fresh run with the skill `review-change`, and fix what it finds.
5. Update the architecture doc and its status line in the same commit. Change "What works on a server" in `docs/architecture/build-order.md` only for what you saw working in step 2.
6. Tell the owner three things: what works now, how you know, and what you did not test. Never write that a check passed if it didn't run.
