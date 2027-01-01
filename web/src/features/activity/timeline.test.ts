import { expect, test } from "vitest";

import type { ActivityEntry } from "../../api";
import { harmless, join } from "./timeline";

const change = (id: string, minute: number, result = "done"): ActivityEntry => ({
  id,
  at: `2026-12-25T12:${String(minute).padStart(2, "0")}:00.000Z`,
  change: { action: "test", result, version: "1.0.0" },
});
const says = (list: ActivityEntry[]) =>
  list.map(({ id, change: about }) => `${id} ${about?.result}`);

test("an older page can't take back how something ended", () => {
  const pages = [[change("b", 9), change("a", 8)], [change("a", 3, "started")]];
  expect(says(join(pages, [], true))).toEqual(["b done", "a done"]);
});

test("news replace what is known, and the rest finds its place", () => {
  const pages = [[change("c", 9), change("b", 5, "started")]];
  const news = [change("e", 12), change("b", 11), change("d", 7), change("old", 1)];
  expect(says(join(pages, news, false))).toEqual(["e done", "b done", "c done", "d done"]);
  expect(says(join(pages, news, true)).at(-1)).toBe("old done");
  expect(says(join([], news, true))).toHaveLength(4);
});

test("what happens after the clock went back is new, whatever its time", () => {
  const pages = [[change("change-9", 9), change("change-8", 8)]];
  const news = [change("change-11", 2), change("change-10", 1), change("change-3", 1)];
  const all = ["change-11 done", "change-10 done", "change-9 done", "change-8 done"];
  expect(says(join(pages, news, false))).toEqual(all);
});

test("the newest of two that happened at once comes first", () => {
  expect(says(join([], [change("b", 1), change("a", 1)], true))).toEqual(["b done", "a done"]);
});

test("news about a task keep who started it", () => {
  const job = { id: "x", kind: "k", subject: "s", state: "running", done: 0, total: 0 };
  const created_at = "2026-12-25T12:00:00.000Z";
  const known = { id: "job-x", at: created_at, by: "ANA", job: { ...job, created_at } };
  const ended = { ...known.job, state: "done" };
  const [entry] = join([[known]], [{ id: "job-x", at: created_at, job: ended }], true);
  expect(entry).toEqual({ ...known, job: ended });
});

test("hostile text", () => {
  expect(harmless("rotate-keys")).toBe("rotate-keys");
  expect(harmless("a\u202Eb\u0000\n\u2028c\u200B")).toBe("a b c");
  expect(harmless("<b>Ștefan</b> 👍")).toBe("<b>Ștefan</b> 👍");
  expect(harmless("👍".repeat(500))).toBe(`${"👍".repeat(80)}…`);
});
