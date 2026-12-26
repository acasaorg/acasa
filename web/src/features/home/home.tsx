import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FormattedMessage, useIntl } from "react-intl";

import type { Metrics } from "../../api";
import { useLost } from "../live/live";
import { metrics } from "../../server";
import { useInside } from "../../shell/inside";
import { size } from "../../texts/format";
import type { TextId } from "../../texts/texts";
import { UpdateLine } from "../selfupdate/line";
import { Numbers } from "../metrics/numbers";
import { House } from "../../ui/house";
import { Title } from "../../ui/title";

/** Little enough that somebody has to do something: under 5% or under 1 GB. */
const almostFull = (m: Metrics | null | undefined): boolean => {
  const { disk_total_bytes: total, disk_used_bytes: used } = m ?? {};
  return total !== undefined && used !== undefined && total - used < Math.max(total / 20, 1e9);
};

export function Home() {
  const { person, live } = useInside();
  const lost = useLost(live);
  const intl = useIntl();
  const { data: now } = useQuery(metrics);

  const state = lost ? "offline" : almostFull(now) ? "full" : "fine";
  const wrong = state === "full";
  const free = (now?.disk_total_bytes ?? 0) - (now?.disk_used_bytes ?? 0);
  const sentences: Record<typeof state, [TextId, TextId]> = {
    fine: ["homeFine", "homeFineText"],
    full: ["homeDiskFull", "homeDiskFullText"],
    offline: ["homeOffline", "homeOfflineText"],
  };
  const [title, text] = sentences[state];

  return (
    <>
      <div
        className={`overflow-hidden text-on-wall transition-colors duration-300 ${wrong ? "bg-warn" : "bg-wall"}`}
      >
        <div className="mx-auto grid max-w-6xl items-end gap-6 px-6 pt-6 wide:grid-cols-2 wide:pt-10">
          <div className="grid gap-3.5 self-center wide:pb-14" aria-live="polite">
            <Title id={title} tab="navHome" />
            <p className="max-w-[40ch] text-[1.0625rem]">
              <FormattedMessage id={text} values={{ free: size(intl, free) }} />
            </p>
          </div>
          <div className="mx-auto w-full max-w-md wide:max-w-none">
            <House look={lost ? "dark" : wrong ? "problem" : "fine"} />
          </div>
        </div>
      </div>
      <main className="mx-auto grid max-w-6xl gap-9 px-6 pt-9 pb-28 wide:pb-9">
        {person.role === "admin" && <UpdateLine />}
        <section className="grid gap-3">
          <h2>
            <FormattedMessage id="appsTitle" />
          </h2>
          <p className="text-soft">
            <FormattedMessage id="appsNone" />
          </p>
        </section>
        {now && <Numbers now={now} old={lost} />}
        {person.role === "admin" && (
          <p>
            <Link
              to="/activity"
              className="inline-flex min-h-11 items-center font-medium text-act underline"
            >
              <FormattedMessage id="activityLink" />
            </Link>
          </p>
        )}
      </main>
    </>
  );
}
