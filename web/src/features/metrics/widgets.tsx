import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { FormattedMessage, type IntlShape, useIntl } from "react-intl";

import type { Metrics } from "../../api";
import { hostNetwork } from "../../server";
import { size } from "../../texts/format";
import type { TextId } from "../../texts/texts";
import { Ago } from "../../ui/ago";
import { TitledCard } from "../../ui/card";
import { StatusPill } from "../../ui/controls";
import { Facts } from "../../ui/facts";
import { MeterBar } from "../../ui/gauges";
import { Icon, type IconName } from "../../ui/icons";

type Target =
  | { to: "/storage" }
  | { to: "/settings/$section"; params: { section: "about" | "backups" } };

/** One number that matters, with room for it from the start. */
export function NumberCard({
  title,
  icon,
  value,
  percent,
  text,
  link,
}: {
  title: TextId;
  icon: IconName;
  value: ReactNode;
  /** How full it is, for what can be full. */
  percent?: number | undefined;
  text?: ReactNode;
  link: Target;
}) {
  return (
    <Link
      {...link}
      className="state press grid min-h-35 content-start gap-2 rounded-tile bg-surface-container p-4 wide:min-h-39 wide:gap-2.5 wide:rounded-card wide:p-5"
    >
      <h2 className="flex items-center gap-2.5 text-sm font-medium text-on-surface-variant">
        <Icon name={icon} className="size-5" />
        <FormattedMessage id={title} />
      </h2>
      <p className="text-xl leading-tight font-semibold tracking-[-0.02em] tabular-nums wide:text-2xl">
        {value || "\u00A0"}
      </p>
      {percent !== undefined && <MeterBar percent={percent} />}
      {text && <p className="text-sm text-on-surface-variant">{text}</p>}
    </Link>
  );
}

const ABOUT: Target = { to: "/settings/$section", params: { section: "about" } };

/** What a number says while the server is away: how old it is. */
export const Old = ({ at }: { at: string }) => (
  <FormattedMessage id="lastKnown" values={{ ago: <Ago since={at} /> }} />
);

export type Now = { now: Metrics | null | undefined; isOld: boolean };

export function StorageCard({ now, isOld }: Now) {
  const intl = useIntl();
  const { disk_used_bytes: used, disk_total_bytes: total } = now ?? {};
  const isKnown = used !== undefined && total !== undefined;
  return (
    <NumberCard
      title="navStorage"
      icon="storage"
      link={{ to: "/storage" }}
      value={
        isKnown && <FormattedMessage id="spaceFree" values={{ size: size(intl, total - used) }} />
      }
      percent={isKnown && total > 0 ? (used / total) * 100 : 0}
      text={
        isOld && now ? (
          <Old at={now.at} />
        ) : (
          isKnown && (
            <FormattedMessage
              id="spaceUsed"
              values={{ used: size(intl, used), total: size(intl, total) }}
            />
          )
        )
      }
    />
  );
}

const percentOf = (intl: IntlShape, value: number) =>
  intl.formatNumber(value / 100, { style: "percent", maximumFractionDigits: 0 });

const degrees = (intl: IntlShape, value: number | undefined) =>
  value !== undefined && (
    <FormattedMessage
      id="processorTemperature"
      values={{ degrees: intl.formatNumber(value, { maximumFractionDigits: 0 }) }}
    />
  );

export function CpuCard({ now, isOld }: Now) {
  const intl = useIntl();
  const busy = now?.cpu_percent;
  return (
    <NumberCard
      title="processorTitle"
      icon="processor"
      link={ABOUT}
      value={busy !== undefined && percentOf(intl, busy)}
      percent={busy ?? 0}
      text={isOld && now ? <Old at={now.at} /> : degrees(intl, now?.temperature_celsius)}
    />
  );
}

export function MemoryCard({ now, isOld }: Now) {
  const intl = useIntl();
  const { memory_used_bytes: used, memory_total_bytes: total } = now ?? {};
  const isKnown = used !== undefined && total !== undefined;
  return (
    <NumberCard
      title="memoryTitle"
      icon="memory"
      link={ABOUT}
      value={isKnown && total > 0 && percentOf(intl, (used / total) * 100)}
      percent={isKnown && total > 0 ? (used / total) * 100 : 0}
      text={
        isOld && now ? (
          <Old at={now.at} />
        ) : (
          isKnown && (
            <FormattedMessage
              id="spaceUsed"
              values={{ used: size(intl, used), total: size(intl, total) }}
            />
          )
        )
      }
    />
  );
}

export function NetworkCard({
  now,
  className,
}: {
  now: Metrics | null | undefined;
  className: string;
}) {
  const intl = useIntl();
  const { data: net } = useQuery(hostNetwork);
  const active = (net?.interfaces ?? []).filter((i) => i.link_up && i.name !== "lo");
  const rate = (bytes: number | undefined) =>
    bytes === undefined ? "—" : `${size(intl, Math.max(0, bytes))}/s`;

  return (
    <TitledCard
      title={<FormattedMessage id="homeWidgetNetwork" />}
      icon="network"
      badge={
        net && (
          <StatusPill>
            {active.length > 0 ? (
              <FormattedMessage id="widgetNetworkInterfaces" values={{ count: active.length }} />
            ) : (
              <FormattedMessage id="widgetNetworkNoLink" />
            )}
          </StatusPill>
        )
      }
      className={className}
    >
      <dl className="grid grid-cols-2 gap-3">
        {(
          [
            ["widgetNetworkDown", now?.network_received_bytes_per_second],
            ["widgetNetworkUp", now?.network_sent_bytes_per_second],
          ] as const
        ).map(([id, bytes]) => (
          <div key={id}>
            <dt className="text-sm text-on-surface-variant">
              <FormattedMessage id={id} />
            </dt>
            <dd className="text-xl font-semibold tracking-[-0.02em] tabular-nums">{rate(bytes)}</dd>
          </div>
        ))}
      </dl>
      {active.length > 0 && (
        <Facts
          className="-my-2"
          facts={active.slice(0, 3).map(({ name, kind, speed_mbps: speed, ipv4, state }) => ({
            name: `${name} · ${kind}`,
            value: speed ? `${speed} Mbps` : (ipv4[0] ?? state),
          }))}
        />
      )}
    </TitledCard>
  );
}
