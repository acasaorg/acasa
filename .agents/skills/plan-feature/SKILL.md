---
name: plan-feature
description: Turn an idea for acasa into one agreed page before any code. Use for every new feature, also a small one, and for a lasting change in a red area.
---

# Plan a feature

Write no code in this skill. The result is a page that the owner agrees to.

1. Read `ROADMAP.md`, and "What works on a server" in `docs/architecture/build-order.md`. If the feature isn't the task under "Now", say so first and ask whether it can wait.
2. Read `docs/non-goals.md`, `docs/architecture/v1-scope.md` and the architecture doc of the area. Then read the code that the feature would touch. Never plan from the docs alone.
3. Write a dated note in `docs/design/`, and list it in `docs/README.md`. Link the issue of the feature:
   - **Goal:** who needs it, and what they can do afterwards.
   - **Out of scope:** what this change leaves out.
   - **Options and decision:** what else was possible, and why not.
   - **Thinnest version:** the smallest version that goes through every layer, from the screen to the program that does the work.
   - **How it fails:** for each step, what happens on a power cut, a full disk, a missing network and a wrong answer. Say what could lose data.
   - **Done when:** the steps that a person does by hand on a real server or in a virtual machine, with the result of each.
   - **Open questions** for the owner.
4. Let several fresh runs check the note. They don't see your conversation or each other's answers, and at least two different models take part. If you can't start another model, ask the owner to. Each gets one question:
   - **Is it a smart choice?** Is it needed now, is there a simpler way, do we already have it?
   - **How does it break?** Lost data, rights, power cuts, two people at once.
   - **Does it fit?** Each claim compared with the real code, the architecture and the other docs. For a feature that isn't red, this run can answer the second question too.

   Correct the note. Do a second round only if the first found something serious.
5. Show the owner the goal, what is out of scope, "done when", what the checks found, also where they disagree, and the open questions. Wait for their answer before any code. The label `accepted` on an issue allows the work on this note, not the code.
