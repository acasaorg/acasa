import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import { type Metrics, signOut } from "../../api";
import { type Live, useLost } from "../live/live";
import { ask, me, metrics } from "../../server";
import { size } from "../../texts/format";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Numbers } from "../metrics/numbers";
import { House } from "../../ui/house";

/** Little enough that somebody has to do something: under 5% or under 1 GB. */
const almostFull = (m: Metrics | null | undefined): boolean => {
  const { disk_total_bytes: total, disk_used_bytes: used } = m ?? {};
  return total !== undefined && used !== undefined && total - used < Math.max(total / 20, 1e9);
};

export function Home({ live }: { live: Live }) {
  const lost = useLost(live);
  const intl = useIntl();
  const say = useProblemText();
  const queries = useQueryClient();
  const { data: now } = useQuery(metrics);
  const leave = useMutation({
    mutationFn: () => ask(signOut()),
    onSuccess: () => {
      live.stop();
      queries.setQueryData(me.queryKey, null);
    },
  });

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
        <header className="mx-auto flex max-w-6xl items-center justify-between px-6 py-2">
          <p className="text-xl font-bold">{brand.name}</p>
          <button
            type="button"
            className="-mr-4 min-h-11 rounded-full px-4 font-medium hover:bg-on-wall/15"
            onClick={() => leave.mutate()}
          >
            <FormattedMessage id="signOut" />
          </button>
        </header>
        {/* Somebody could walk away from a shared computer and still be signed in. */}
        {leave.error && (
          <p role="alert" className="mx-auto max-w-6xl px-6 pb-2 text-end font-medium">
            {say(leave.error)}
          </p>
        )}
        <div className="mx-auto grid max-w-6xl items-end gap-6 px-6 pt-6 wide:grid-cols-2 wide:pt-10">
          <div className="grid gap-3.5 self-center wide:pb-14" aria-live="polite">
            <h1>
              <FormattedMessage id={title} />
            </h1>
            <p className="max-w-[40ch] text-[1.0625rem]">
              <FormattedMessage id={text} values={{ free: size(intl, free) }} />
            </p>
          </div>
          <div className="mx-auto w-full max-w-md wide:max-w-none">
            <House look={lost ? "dark" : wrong ? "problem" : "fine"} />
          </div>
        </div>
      </div>
      <main className="mx-auto grid max-w-6xl gap-9 px-6 py-9">
        <section className="grid gap-3">
          <h2>
            <FormattedMessage id="appsTitle" />
          </h2>
          <p className="text-soft">
            <FormattedMessage id="appsNone" />
          </p>
        </section>
        {now && <Numbers now={now} old={lost} />}
      </main>
    </>
  );
}
