import { expect, test } from "vitest";

import { chooseLanguage } from "./texts";

test.each([
  [["ro-RO", "en"], "ro"],
  [["de", "RO"], "ro"],
  [["de-DE"], "en"],
  [["toString", "constructor"], "en"],
  [[], "en"],
])("%j", (wanted, language) => {
  expect(chooseLanguage(wanted)).toBe(language);
});
