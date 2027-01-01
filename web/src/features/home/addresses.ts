import type { HostNetwork } from "../../api";

/** The addresses of the server on the home network, the one that leads to the router first. */
export function localAddresses(net: HostNetwork | undefined): { name: string; ip: string }[] {
  const router = net?.gateways.toSorted((a, b) => a.metric - b.metric)[0]?.interface;
  return (net?.interfaces ?? [])
    .filter(({ link_up: isUp }) => isUp)
    .toSorted((a, b) => Number(b.name === router) - Number(a.name === router))
    .flatMap(({ name, ipv4 }) =>
      ipv4
        .map((address) => address.split("/")[0] ?? "")
        .filter((ip) => ip && !ip.startsWith("127."))
        .map((ip) => ({ name, ip })),
    );
}
