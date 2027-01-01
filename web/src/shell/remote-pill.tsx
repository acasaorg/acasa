import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type IntlShape, useIntl } from "react-intl";

import type { RemoteAccessStatus } from "../api";
import { remoteAccessStatus } from "../server";
import { StatusPill } from "../ui/status-pill";
import { useInside } from "./inside";

const names = new Map([
  ["tailscale", "Tailscale"],
  ["headscale", "Headscale"],
  ["netbird", "NetBird"],
  ["pangolin", "Pangolin"],
]);

export const providerName = (id = "") => names.get(id) ?? (id || "Remote");

const words = {
  connected: "remoteConnected",
  needs_admin: "remoteNeedsSignIn",
  connecting: "remoteConnecting",
  disconnected: "remoteDisconnected",
  error: "remoteError",
  not_configured: "remoteOff",
} as const;

type State = Pick<RemoteAccessStatus, "state" | "provider">;

export const remoteText = (intl: IntlShape, { state, provider }: State) =>
  intl.formatMessage({ id: words[state] }, { provider: providerName(provider) });

const toneOf = (state: State["state"]) =>
  state === "connected" ? "accent" : state === "error" ? "danger" : "neutral";

export function RemotePill({ status }: { status: State }) {
  const intl = useIntl();
  return <StatusPill tone={toneOf(status.state)}>{remoteText(intl, status)}</StatusPill>;
}

/** Whether the server can be reached from outside. For admins it leads to the settings. */
export function RemoteStatus() {
  const { person } = useInside();
  const { data } = useQuery(remoteAccessStatus);
  if (!data) return null;
  const pill = <RemotePill status={data} />;
  if (person.role !== "admin") return pill;
  return (
    <Link
      to="/settings/$section"
      params={{ section: "remote" }}
      className="state -my-2 inline-flex min-h-11 items-center rounded-full"
    >
      {pill}
    </Link>
  );
}
