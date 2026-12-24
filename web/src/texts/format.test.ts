import { createIntl } from "react-intl";
import { expect, test } from "vitest";

import { duration, size } from "./format";

const en = createIntl({ locale: "en" });
const ro = createIntl({ locale: "ro" });
const plain = (text: string) => text.replaceAll("\u00a0", " ");

test.each([
  [0, "0 bytes", "0 byți"],
  [999, "999 bytes", "999 de byți"],
  [1000, "1 kB", "1 kB"],
  [999_600, "1 MB", "1 MB"],
  [2_640_000_000_000, "2.6 TB", "2,6 TB"],
  [12_600_000_000, "13 GB", "13 GB"],
])("%i bytes", (bytes, english, romanian) => {
  expect(plain(size(en, bytes))).toBe(english);
  expect(plain(size(ro, bytes))).toBe(romanian);
});

test("waiting is rounded up", () => {
  expect(duration(en, 30)).toBe("30 seconds");
  expect(duration(en, 61)).toBe("2 minutes");
  expect(plain(duration(ro, 30))).toBe("30 de secunde");
});
