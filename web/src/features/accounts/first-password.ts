// Without i, l, o, 0 and 1, which look alike on paper.
const LETTERS = "abcdefghjkmnpqrstuvwxyz23456789";

/** A password to read out loud or write down: four groups of four. */
export function makeFirstPassword(): string {
  const random = crypto.getRandomValues(new Uint32Array(16));
  const letters = Array.from(random, (n) => LETTERS[n % LETTERS.length]).join("");
  return letters.replaceAll(/(.{4})(?=.)/g, "$1-");
}
