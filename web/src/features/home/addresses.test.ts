import { expect, test } from "vitest";

import { localAddresses } from "./addresses";

const card = (name: string, ipv4: string[], link_up = true) => ({
  name,
  ipv4,
  ipv6: [],
  kind: "ethernet",
  link_up,
  state: "up",
});

test("the address that leads to the router comes first", () => {
  const net = {
    dns: [],
    search_domains: [],
    gateways: [{ address: "192.168.1.1", family: "ipv4", interface: "eth0", metric: 100 }],
    interfaces: [
      card("lo", ["127.0.0.1/8"]),
      card("docker0", ["172.18.0.1/16"]),
      card("eth1", ["10.0.0.2/24"], false),
      card("eth0", ["192.168.1.20/24"]),
    ],
  };
  expect(localAddresses(net).map(({ ip }) => ip)).toEqual(["192.168.1.20", "172.18.0.1"]);
  expect(localAddresses(undefined)).toEqual([]);
});
