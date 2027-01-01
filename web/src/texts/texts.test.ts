import { expect, test } from "vitest";

import { chooseLanguage } from "./texts";

test.each([
  [["ro-RO", "en"], "ro"],
  [["de", "RO"], "ro"],
  [["de-DE"], "en"],
  [["toString", "constructor"], "en"],
  [["ro-MD"], "ro"],
  [["EN-us", "ro"], "en"],
  [["fr", "ro", "en"], "ro"],
  [[], "en"],
])("%j", (wanted, language) => {
  expect(chooseLanguage(wanted)).toBe(language);
});
