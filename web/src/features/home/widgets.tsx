import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FormattedMessage, useIntl } from "react-intl";

import { listActivity } from "../../api";
import {
  ACTIVITY,
  alerts,
  ask,
  backupsStatus,
  hostNetwork,
  httpsStatus,
  remoteAccessStatus,
  systemSpecs,
} from "../../server";
import { RemoteStatus } from "../../shell/remote-pill";
import { useInside } from "../../shell/inside";
import { size } from "../../texts/format";
import { uptime } from "../../texts/uptime";
import { Ago } from "../../ui/ago";
import { TitledCard } from "../../ui/card";
import { CopyChip, StatusPill } from "../../ui/controls";
import { type Fact, Facts } from "../../ui/facts";
import { MiniSparkline } from "../../ui/gauges";
import { useCpuHistory } from "../metrics/history";
import { NetworkCard, NumberCard, type Now } from "../metrics/widgets";
import { localAddresses } from "./addresses";
import type { WidgetId } from "./layout";

export const backupWords = {
  healthy: "widgetBackupsHealthy",
  warning: "widgetBackupsWarning",
  failed: "widgetBackupsFailed",
  not_configured: "widgetBackupsNotConfigured",
} as const;

export function BackupCard() {
  const { data } = useQuery(backupsStatus);
  const isReady = data && data.state !== "not_configured";
  return (
    <NumberCard
      title="homeLastBackup"
      icon="backup"
      link={{ to: "/settings/$section", params: { section: "backups" } }}
      value={
        data &&
        (isReady && data.last_verified_at ? (
          <span className="first-letter:uppercase">
            <Ago since={data.last_verified_at} />
          </span>
        ) : (
          <FormattedMessage id={backupWords[data.state]} />
        ))
      }
      text={isReady && data.last_verified_at && <FormattedMessage id={backupWords[data.state]} />}
    />
  );
}

/** What is inside the server, and whether it can be reached from outside. */
export function ServerCard() {
  const { person } = useInside();
  return (
    <TitledCard
      title={<FormattedMessage id="settingsAboutTitle" />}
      icon="info"
      badge={<RemoteStatus />}
      className="two:col-span-3"
    >
      <Facts facts={useSpecs()} className="-my-3" />
      {person.role === "admin" && <CpuLine />}
    </TitledCard>
  );
}

/** How busy the processor was in the last minutes. */
const CpuLine = () => (
  <div className="grid gap-1 text-[0.8125rem] text-on-surface-variant">
    <FormattedMessage id="homeWidgetCpu" />
    <MiniSparkline values={useCpuHistory()} />
  </div>
);

const say = (id: "specsCpu" | "specsMemory" | "specsOs" | "specsUptime") => (
  <FormattedMessage id={id} />
);

/** The hardware and the system, as names and values. */
export function useSpecs(): Fact[] {
  const intl = useIntl();
  const { data: specs } = useQuery(systemSpecs);
  return [
    {
      name: say("specsCpu"),
      value: specs && (
        <>
          {specs.cpu_model}
          <span className="block font-normal text-on-surface-variant">
            <FormattedMessage id="specsCores" values={{ count: specs.cpu_cores }} />
            {" · "}
            {specs.architecture}
          </span>
        </>
      ),
    },
    { name: say("specsMemory"), value: specs && size(intl, specs.memory_total_bytes) },
    {
      name: say("specsOs"),
      value: specs && (
        <>
          {specs.os_name}
          <span className="block font-normal text-on-surface-variant">{specs.kernel}</span>
        </>
      ),
    },
    { name: say("specsUptime"), value: specs && uptime(intl, specs.uptime_seconds) },
  ];
}

function AddressesCard({ isAdmin, className }: { isAdmin: boolean; className: string }) {
  const intl = useIntl();
  const { data: https } = useQuery(httpsStatus);
  const { data: remote } = useQuery(remoteAccessStatus);
  const { data: net } = useQuery({ ...hostNetwork, enabled: isAdmin });
  const from = (id: "widgetAddressesRemote" | "widgetAddressesLocal", more: string) =>
    `${intl.formatMessage({ id })} · ${more}`;

  const rows = [
    ...(https?.domain
      ? [
          {
            label: intl.formatMessage({ id: "widgetAddressesHttps" }),
            value: `https://${https.domain}`,
          },
        ]
      : []),
    ...(remote?.addresses ?? []).map(({ label, url }) => ({
      label: from("widgetAddressesRemote", label),
      value: url,
    })),
    ...(net?.mdns_hostname
      ? [
          {
            label: intl.formatMessage({ id: "widgetAddressesMdns" }),
            value: `http://${net.mdns_hostname}`,
          },
        ]
      : []),
    ...localAddresses(net).map(({ name, ip }) => ({
      label: from("widgetAddressesLocal", name),
      value: `http://${ip}`,
    })),
  ];
  if (rows.length === 0) {
    rows.push({
      label: intl.formatMessage({ id: "widgetAddressesCurrent" }),
      value: window.location.origin,
    });
  }

  return (
    <TitledCard
      title={<FormattedMessage id="homeWidgetAddresses" />}
      icon="globe"
      badge={
        https && (
          <StatusPill>
            <FormattedMessage
              id={https.request_secure ? "widgetAddressesHttpsBadge" : "widgetAddressesHttpBadge"}
            />
          </StatusPill>
        )
      }
      className={className}
    >
      <div className="grid gap-2">
        {rows.slice(0, 4).map((row) => (
          <CopyChip key={`${row.label}:${row.value}`} label={row.label} value={row.value} />
        ))}
      </div>
    </TitledCard>
  );
}

const linkClass =
  "justify-self-start font-medium text-primary underline-offset-4 hover:underline min-h-6";

function ActivityCard({ className }: { className: string }) {
  const { data } = useQuery({
    queryKey: [ACTIVITY, "home-summary"],
    queryFn: () => ask(listActivity({ query: { limit: 4 } })),
  });
  const entries = data?.entries ?? [];

  return (
    <TitledCard
      title={<FormattedMessage id="homeWidgetActivity" />}
      icon="activity"
      className={className}
    >
      {data && entries.length === 0 ? (
        <p className="text-on-surface-variant">
          <FormattedMessage id="widgetActivityEmpty" />
        </p>
      ) : (
        <Facts
          className="-my-3"
          facts={entries.map(({ id, change, job, at }) => ({
            name: change?.action ?? job?.kind ?? id,
            value: <Ago since={at} />,
          }))}
        />
      )}
      <Link to="/activity" className={linkClass}>
        <FormattedMessage id="activityLink" />
      </Link>
    </TitledCard>
  );
}

function AlertsCard({ className }: { className: string }) {
  const { data: inbox } = useQuery(alerts);
  const unread = inbox?.unread ?? 0;
  return (
    <TitledCard
      title={<FormattedMessage id="homeWidgetAlerts" />}
      icon="alerts"
      className={className}
    >
      <p className={unread > 0 ? "text-xl font-semibold" : "text-on-surface-variant"}>
        {unread > 0 ? (
          <FormattedMessage id="widgetAlertsUnread" values={{ count: unread }} />
        ) : (
          <FormattedMessage id="widgetAlertsAllClear" />
        )}
      </p>
      <Link to="/alerts" className={linkClass}>
        <FormattedMessage id="navAlerts" />
      </Link>
    </TitledCard>
  );
}

/** One of the cards below the apps, which everybody orders as they like. */
export function HomeCard({
  id,
  size: width,
  isAdmin,
  now,
}: { id: WidgetId; size: "compact" | "wide"; isAdmin: boolean } & Pick<Now, "now">) {
  const className = width === "wide" ? "two:col-span-3" : "two:col-span-2";
  switch (id) {
    case "network":
      return <NetworkCard now={now} className={className} />;
    case "addresses":
      return <AddressesCard isAdmin={isAdmin} className={className} />;
    case "activity":
      return <ActivityCard className={className} />;
    case "alerts":
      return <AlertsCard className={className} />;
    default:
      return null;
  }
}
