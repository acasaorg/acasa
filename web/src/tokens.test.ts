import { expect, test } from "vitest";

import tokens from "../../design/tokens.json";

type Color = keyof typeof tokens.color;

function brightness(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5]
    .map((i) => Number.parseInt(hex.slice(i, i + 2), 16) / 255)
    .map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [light = 0, dark = 0] = [brightness(a), brightness(b)].toSorted((x, y) => y - x);
  return (light + 0.05) / (dark + 0.05);
}

// WCAG AA: 4.5 for text, and 3 for the edge of something to press.
const pairs: [Color, Color, number][] = [
  ["ink", "page", 4.5],
  ["ink", "card", 4.5],
  ["soft", "page", 4.5],
  ["soft", "card", 4.5],
  ["problem", "page", 4.5],
  ["problem", "card", 4.5],
  ["act", "page", 4.5],
  ["act", "card", 4.5],
  ["on-act", "act", 4.5],
  ["on-wall", "wall", 4.5],
  ["on-wall", "warn", 4.5],
  ["edge", "page", 3],
  ["edge", "card", 3],
  ["lamp", "wall", 3],
  ["lamp", "warn", 3],
];

const cases = (["light", "dark"] as const).flatMap((theme) =>
  pairs.map((p) => [theme, ...p] as const),
);

test.each(cases)("%s: %s on %s", (theme, front, back, least) => {
  expect(contrast(tokens.color[front][theme], tokens.color[back][theme])).toBeGreaterThanOrEqual(
    least,
  );
});
