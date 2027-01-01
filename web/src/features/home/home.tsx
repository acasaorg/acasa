import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import type { Metrics } from "../../api";
import { alerts, metrics, systemSpecs } from "../../server";
import { useInside } from "../../shell/inside";
import { usePreferences } from "../../shell/look";
import { pageClass } from "../../shell/page";
import { size } from "../../texts/format";
import type { TextId } from "../../texts/texts";
import { uptime } from "../../texts/uptime";
import { Button } from "../../ui/button";
import { Icon } from "../../ui/icons";
import { Title } from "../../ui/title";
import { OnboardingGuide } from "../accounts/onboarding";
import { useLost } from "../live/live";
import { CpuCard, MemoryCard, type Now, StorageCard } from "../metrics/widgets";
import { UpdateLine } from "../selfupdate/line";
import { Apps } from "./apps";
import { placeOf, resolveLayout, type WidgetId } from "./layout";
import { BackupCard, HomeCard, ServerCard } from "./widgets";

const CustomizeSheet = lazy(() => import("./customize-sheet"));

/** Little enough that somebody has to do something: under 5% or under 1 GB. */
const almostFull = (m: Metrics | null | undefined): boolean => {
  const { disk_total_bytes: total, disk_used_bytes: used } = m ?? {};
  return total !== undefined && used !== undefined && total - used < Math.max(total / 20, 1e9);
};

export function Home() {
  const { person, live } = useInside();
  const isOld = useLost(live);
  const { data: now } = useQuery(metrics);
  const { data: specs } = useQuery(systemSpecs);
  const intl = useIntl();
  const { preferences } = usePreferences();
  const [isCustomizing, setCustomizing] = useState(false);

  const isAdmin = person.role === "admin";
  const shown = resolveLayout(person.role, preferences.home_layout).filter((w) => w.visible);
  const at = (place: ReturnType<typeof placeOf>) => shown.filter(({ id }) => placeOf(id) === place);

  return (
    <main className={pageClass}>
      <div className="flex items-start justify-between gap-4">
        <div className="grid min-w-0 flex-1 gap-1">
          {/* The name of the device comes from its system. */}
          <Title id="navHome">{specs ? specs.hostname : "\u00A0"}</Title>
          <Status now={now} isOld={isOld} />
        </div>
        <Button
          look="outline"
          aria-label={intl.formatMessage({ id: "homeCustomize" })}
          onClick={() => setCustomizing(true)}
          className="w-11 px-0! wide:w-auto wide:px-5.5!"
        >
          <Icon name="customize" className="size-5" />
          <span className="hidden wide:inline">
            <FormattedMessage id="homeCustomize" />
          </span>
        </Button>
      </div>

      {isAdmin && at("numbers").length > 0 && (
        <div className="grid grid-cols-2 gap-2.5 two:grid-cols-4 wide:gap-4">
          {at("numbers").map(({ id }) => (
            <NumberOf key={id} id={id} now={now} isOld={isOld} />
          ))}
        </div>
      )}
      {at("apps").length > 0 && <Apps isAdmin={isAdmin} />}
      {isAdmin && <UpdateLine />}
      {isAdmin && <OnboardingGuide />}

      <div className="grid grid-cols-1 gap-2.5 two:grid-cols-6 wide:gap-4">
        <ServerCard />
        {at("cards").map((widget) => (
          <HomeCard key={widget.id} id={widget.id} size={widget.size} isAdmin={isAdmin} now={now} />
        ))}
      </div>

      {isCustomizing && (
        <Suspense>
          <CustomizeSheet role={person.role} onClose={() => setCustomizing(false)} />
        </Suspense>
      )}
    </main>
  );
}

function NumberOf({ id, ...now }: { id: WidgetId } & Now) {
  switch (id) {
    case "storage":
      return <StorageCard {...now} />;
    case "cpu":
      return <CpuCard {...now} />;
    case "memory":
      return <MemoryCard {...now} />;
    default:
      return <BackupCard />;
  }
}

/** One sentence: all is well, or what is wrong and what to do. */
function Status({ now, isOld }: Now) {
  const intl = useIntl();
  const { data: inbox } = useQuery(alerts);
  const { data: specs } = useQuery(systemSpecs);
  const alarm = inbox?.alerts.some((a) => a.severity === "critical" && !a.read_at) ?? false;
  const state = isOld ? "offline" : almostFull(now) ? "full" : alarm ? "alert" : "fine";

  if (state === "fine") {
    return (
      <p aria-live="polite" className="text-on-surface-variant">
        <FormattedMessage id="homeFine" />{" "}
        {specs && (
          <FormattedMessage id="homeUp" values={{ time: uptime(intl, specs.uptime_seconds) }} />
        )}
      </p>
    );
  }
  const sentences: Record<typeof state, [TextId, TextId]> = {
    full: ["homeDiskFull", "homeDiskFullText"],
    alert: ["homeAlert", "homeAlertText"],
    offline: ["homeOffline", "homeOfflineText"],
  };
  const [title, text] = sentences[state];
  const free = (now?.disk_total_bytes ?? 0) - (now?.disk_used_bytes ?? 0);
  return (
    <div
      aria-live="polite"
      className={`mt-2 flex items-start gap-3 rounded-tile px-4 py-3 ${
        state === "offline" ? "bg-surface-container-high" : "bg-warn text-on-warn"
      }`}
    >
      <Icon name="warning" />
      <p className="max-w-[70ch]">
        <strong className="font-semibold">
          <FormattedMessage id={title} />
        </strong>{" "}
        <FormattedMessage id={text} values={{ free: size(intl, free) }} />{" "}
        {state === "alert" && (
          <Link to="/alerts" className="font-semibold underline outline-on-warn">
            <FormattedMessage id="navAlerts" />
          </Link>
        )}
      </p>
    </div>
  );
}
