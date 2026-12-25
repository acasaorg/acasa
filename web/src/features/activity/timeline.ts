import type { ActivityEntry } from "../../api";

/** The number of a change in the audit log. It only grows, unlike the time. 0 for a task. */
const numberOf = ({ id }: ActivityEntry) => Number(/^change-(\d+)$/.exec(id)?.[1] ?? 0);

/**
 * Joins the pages that were asked for with what happened since, newest first. An ID
 * stays the same while something goes on: the news know best, then the newer page.
 * With isAll, there are no older pages.
 */
export function join(
  pages: ActivityEntry[][],
  news: ActivityEntry[],
  isAll: boolean,
): ActivityEntry[] {
  const list = new Map<string, ActivityEntry>();
  for (const entry of pages.flat()) if (!list.has(entry.id)) list.set(entry.id, entry);
  const oldest = [...list.values()].at(-1);
  const highest = Math.max(0, ...[...list.values()].map(numberOf));
  const isNew = (entry: ActivityEntry) => highest > 0 && numberOf(entry) > highest;
  const added: ActivityEntry[] = [];
  for (const entry of news) {
    const known = list.get(entry.id);
    if (known?.job) list.set(entry.id, { ...known, ...entry }); // the news don't say who started it
    else if (known) {
      list.delete(entry.id); // its end is a new entry in the log
      added.push(entry);
    } else if (isAll || !oldest || entry.at >= oldest.at || isNew(entry)) added.push(entry);
    // Anything else belongs to a page that nobody has opened yet.
  }
  const all = [...list.values()];
  for (const entry of added.toReversed()) {
    // After the clock went back, a new change still comes before the older ones.
    const isBelow = (other: ActivityEntry) =>
      isNew(entry) && numberOf(other) > 0 && numberOf(other) < numberOf(entry);
    const place = all.findIndex((other) => other.at <= entry.at || isBelow(other));
    all.splice(place < 0 ? all.length : place, 0, entry);
  }
  return all;
}

/**
 * Values in the log can come from a newer version, or from somebody with bad
 * intentions. Without characters that nobody sees, some of which turn the text
 * around them, and never long enough to hide the rest of the page.
 */
export function harmless(text: string): string {
  const visible = text.replaceAll(/[\p{C}\p{Zl}\p{Zp}]+/gu, " ").trim();
  const letters = Array.from(visible);
  return letters.length > 80 ? `${letters.slice(0, 80).join("")}…` : visible;
}
