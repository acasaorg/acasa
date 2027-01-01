---
name: plan-feature
description: Turn an idea for acasa into one agreed page before any code. Use when the owner asks for a new feature, or for a lasting change in a red area.
---

# Plan a feature

Write no code in this skill. The result is a page that the owner agrees to.

1. Read "What works on a server" and the current step in `docs/architecture/build-order.md`. If the feature belongs to a later step, say so first and ask whether it can wait.
2. Read `docs/non-goals.md`, `docs/architecture/v1-scope.md` and the architecture doc of the area. Then read the code that the feature would touch. Never plan from the docs alone.
3. Write a dated note in `docs/design/`, and list it in `docs/README.md`. Link the issue of the feature:
   - **Goal:** who needs it, and what they can do afterwards.
   - **Out of scope:** what this change leaves out.
   - **Options and decision:** what else was possible, and why not.
   - **Thinnest version:** the smallest version that goes through every layer, from the screen to the program that does the work.
   - **How it fails:** for each step, what happens on a power cut, a full disk, a missing network and a wrong answer. Say what could lose data.
   - **Done when:** the steps that a person does by hand on a real server or in a virtual machine, with the result of each.
   - **Open questions** for the owner.
4. Let a fresh run without your conversation attack the note. It compares each claim with the code and looks for missing steps. Correct the note and repeat until it finds nothing serious, at most three times. Then show the owner what is left.
5. Show the owner the goal, what is out of scope, "done when" and the open questions. Wait for their answer before any code. The label `accepted` on an issue allows the work on this note, not the code.
