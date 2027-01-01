import { useQuery } from "@tanstack/react-query";
import { Outlet, useParams } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import { hostNetwork, metrics, systemSpecs } from "../../server";
import { useInside } from "../../shell/inside";
import { pageClass } from "../../shell/page";
import { useSignOut } from "../../shell/sign-out";
import { Avatar } from "../../shell/top-bar";
import { ServerStatus } from "../../shell/server-status";
import { size } from "../../texts/format";
import { uptime } from "../../texts/uptime";
import { Button } from "../../ui/button";
import { Facts } from "../../ui/facts";
import { MeterBar } from "../../ui/gauges";
import { Icon } from "../../ui/icons";
import { Title } from "../../ui/title";
import { localAddresses } from "../home/addresses";
import { plain } from "../selfupdate/result";

/** Who is here and how the server is, beside the settings or one of their parts. */
export function SettingsPage() {
  const { person } = useInside();
  const signOut = useSignOut();
  const isInside = useParams({ strict: false }).section !== undefined;
  // On a narrow screen, an open part has the page for itself.
  const beside = isInside ? "hidden two:grid" : "grid";

  return (
    <main className={pageClass}>
      {isInside ? (
        <p className="hidden text-[1.875rem] leading-[1.2] font-semibold tracking-[-0.02em] two:block">
          <FormattedMessage id="navSettings" />
        </p>
      ) : (
        <Title id="navSettings" />
      )}
      <div className="grid grid-cols-1 gap-x-7 gap-y-5 two:grid-cols-[296px_minmax(0,1fr)] two:grid-rows-[auto_1fr] two:gap-y-3">
        <div
          className={`${beside} grid-cols-[auto_1fr] items-center gap-x-4 rounded-panel bg-primary-container px-5 py-4 text-on-primary-container two:grid-cols-1 two:justify-items-center two:gap-y-1.5 two:py-5.5 two:text-center`}
        >
          <Avatar
            name={person.name}
            className="row-span-2 size-14 text-2xl two:row-span-1 two:size-18 two:text-3xl"
          />
          <p className="self-end text-[1.375rem] leading-tight font-semibold wrap-anywhere two:mt-1.5">
            {person.name}
          </p>
          <p className="self-start">
            <FormattedMessage id={person.role === "admin" ? "roleAdmin" : "roleMember"} />
          </p>
        </div>

        <div className="two:col-start-2 two:row-span-2 two:row-start-1">
          <Outlet />
        </div>

        <div className={`${beside} content-start gap-3`}>
          <Summary />
          <Button look="outline" onClick={signOut}>
            <Icon name="logout" className="size-5" />
            <FormattedMessage id="signOut" />
          </Button>
          {person.role === "admin" && <Usage />}
          <div className="wide:hidden">
            <ServerStatus />
          </div>
        </div>
      </div>
    </main>
  );
}

function Summary() {
  const intl = useIntl();
  const { person } = useInside();
  const { data: specs } = useQuery(systemSpecs);
  // Only admins may see the network of the server.
  const { data: net } = useQuery({ ...hostNetwork, enabled: person.role === "admin" });
  const address = localAddresses(net)[0];
  return (
    <Facts
      className="rounded-card bg-surface-container px-4.5"
      facts={[
        { name: <FormattedMessage id="settingsServerNameLabel" />, value: specs?.hostname },
        {
          name: <FormattedMessage id="settingsRunning" />,
          value: specs && `${brand.name} ${plain(specs.acasa_version)}`,
        },
        ...(address
          ? [{ name: <FormattedMessage id="settingsLocalAddress" />, value: address.ip }]
          : []),
        {
          name: <FormattedMessage id="settingsUpFor" />,
          value: specs && uptime(intl, specs.uptime_seconds),
        },
      ]}
    />
  );
}

/** How full and how busy the server is. A phone shows this on the home screen only. */
function Usage() {
  const intl = useIntl();
  const { data: now } = useQuery(metrics);
  if (!now) return null;
  const {
    disk_used_bytes: disk,
    disk_total_bytes: disks,
    memory_used_bytes: memory,
    memory_total_bytes: memories,
    cpu_percent: busy,
    temperature_celsius: warm,
  } = now;
  const used = (part: number, whole: number) => (
    <FormattedMessage
      id="spaceUsed"
      values={{ used: size(intl, part), total: size(intl, whole) }}
    />
  );
  const percent = (value: number) =>
    intl.formatNumber(value / 100, { style: "percent", maximumFractionDigits: 0 });
  return (
    <div className="hidden gap-3 two:grid">
      {disk !== undefined && disks && (
        <Used
          name={<FormattedMessage id="navStorage" />}
          value={<FormattedMessage id="spaceFree" values={{ size: size(intl, disks - disk) }} />}
          percent={(disk / disks) * 100}
          text={used(disk, disks)}
        />
      )}
      {memory !== undefined && memories && (
        <Used
          name={<FormattedMessage id="memoryTitle" />}
          value={percent((memory / memories) * 100)}
          percent={(memory / memories) * 100}
          text={used(memory, memories)}
        />
      )}
      {busy !== undefined && (
        <Used
          name={<FormattedMessage id="processorTitle" />}
          value={percent(busy)}
          percent={busy}
          text={
            warm !== undefined && (
              <FormattedMessage
                id="processorTemperature"
                values={{ degrees: intl.formatNumber(warm, { maximumFractionDigits: 0 }) }}
              />
            )
          }
        />
      )}
    </div>
  );
}

const Used = ({
  name,
  value,
  percent,
  text,
}: {
  name: ReactNode;
  value: ReactNode;
  percent: number;
  text: ReactNode;
}) => (
  <div className="grid gap-1.5 rounded-card bg-surface-container px-4.5 py-4 text-sm text-on-surface-variant">
    <p>{name}</p>
    <p className="text-[1.0625rem] font-semibold text-on-surface tabular-nums">{value}</p>
    <MeterBar percent={percent} />
    {text && <p>{text}</p>}
  </div>
);
