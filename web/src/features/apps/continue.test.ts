import { expect, test } from "vitest";

import { addressOf } from "./continue";

const apps = [{ id: "photos", port: 8100, state: "open" }];

test.each([
  ["http://acasa.local/?app=photos", "http://acasa.local:8100/"],
  ["https://acasa.local:8443/?app=photos", "https://acasa.local:8100/"],
  ["http://[fd00::1]/?app=photos", "http://[fd00::1]:8100/"],
  ["http://acasa.local/?app=//evil.example", undefined],
  ["http://acasa.local/?app=notes", undefined],
  ["http://acasa.local/", undefined],
])("%s goes on to %s", (page, address) => {
  expect(addressOf(new URL(page), apps)).toBe(address);
});

// With no_port, another program has the port, and would receive the session.
test.each([
  ["open", "http://acasa.local:8100/"],
  ["closed", "http://acasa.local:8100/"],
  ["no_port", undefined],
  ["something new", undefined],
])("an app that is %s", (state, address) => {
  const page = new URL("http://acasa.local/?app=photos");
  expect(addressOf(page, [{ id: "photos", port: 8100, state }])).toBe(address);
});
