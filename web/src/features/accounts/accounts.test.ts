import { expect, test } from "vitest";

import { deviceOf } from "./device";
import { makeFirstPassword } from "./first-password";

test("a first password is long, easy to read and never the same", () => {
  const made = new Set(Array.from({ length: 200 }, makeFirstPassword));
  expect(made.size).toBe(200);
  for (const text of made) expect(text).toMatch(/^([a-hjkmnp-z2-9]{4}-){3}[a-hjkmnp-z2-9]{4}$/);
});

test.each([
  ["Mozilla/5.0 (X11; Linux x86_64; rv:150.0) Gecko/20100101 Firefox/150.0", "Firefox", "Linux"],
  [
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36 Edg/150.0.0.0",
    "Edge",
    "Windows",
  ],
  [
    "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Mobile Safari/537.36",
    "Chrome",
    "Android",
  ],
  [
    "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
    "Safari",
    "iPhone",
  ],
])("recognises %s", (client, browser, system) => {
  expect(deviceOf(client)).toEqual({ browser, system });
});

test("doesn't guess", () => {
  expect(deviceOf("curl/8.17")).toBeUndefined();
  expect(deviceOf("")).toBeUndefined();
});
