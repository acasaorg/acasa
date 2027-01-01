import { expect, test } from "vitest";

import { sectionOf, sectionsFor } from "./sections";

test.each([
  ["general", "about"],
  ["appearance", "appearance"],
  ["remote", "remote"],
  ["users", "people"],
  ["storage", "disks"],
  ["notifications", "notifications"],
  ["updates", "updates"],
  ["nonsense", undefined],
])("an old link to %s opens %s", (before, now) => {
  expect(sectionOf(before)).toBe(now);
});

test("a member sees only what they may open", () => {
  const member = {
    id: "1",
    name: "Ion",
    role: "member" as const,
    must_change_password: false,
    created_at: "",
  };
  expect(sectionsFor(member).map(({ id }) => id)).toEqual([
    "account",
    "appearance",
    "language",
    "about",
  ]);
  expect(sectionsFor({ ...member, role: "admin" })).toHaveLength(11);
});
