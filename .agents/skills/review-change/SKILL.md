---
name: review-change
description: Review a change to acasa that another run wrote, and report only real problems. Use before red changes are pushed, or when the owner asks for a review.
---

# Review a change

You must not have written this change. If you did, stop and say that a fresh run is needed. Change nothing.

1. Read the design note or the issue, the whole diff, and `REVIEW.md`. Don't read the author's explanation before you have your own opinion.
2. Find the risk level in `docs/architecture/pull-requests.md`. In a red change, read every line, and the code that calls it.
3. Try to break it: a power cut between two steps, the same request twice, two people at once, a full disk, a missing disk, a person without the right.
4. Check that the change is reachable. Find what calls the new code in a real program. Code that only tests call is a part, not a feature, and the docs must say so.
5. Check the tests. Would each one fail without the change? Does one only repeat what the code says? Was one weakened?
6. Report each problem with its file and line, how to make it happen and what it costs the user. Put lost data, rights and broken updates first. Leave out matters of taste.
7. Say what you didn't check. "No problems found" without that list isn't a review.
