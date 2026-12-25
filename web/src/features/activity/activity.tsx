import { infiniteQueryOptions, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { type ActivityEntry, type Change, type Job, listActivity } from "../../api";
import { ACTIVITY, ask, news, people } from "../../server";
import { useInside } from "../../shell/inside";
import { NotHere } from "../../shell/not-here";
import { Page } from "../../shell/page";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { Problem } from "../../ui/form";
import { useLost } from "../live/live";
import { harmless, join } from "./timeline";

const activity = infiniteQueryOptions({
  queryKey: [ACTIVITY],
  queryFn: ({ pageParam }) =>
    ask(listActivity({ query: { limit: 50, ...(pageParam && { before: pageParam }) } })),
  initialPageParam: "",
  getNextPageParam: ({ older }) => older,
});

export function Activity() {
  const { person } = useInside();
  return person.role === "admin" ? <Timeline /> : <NotHere />;
}

/** Says who has an account. */
type NameOf = (account: string | undefined) => string;

function useNames(): { nameOf: NameOf; isPending: boolean } {
  const intl = useIntl();
  // Somebody may have a new name since the last visit.
  const { data, isPending } = useQuery({ ...people, staleTime: 0 });
  const names = new Map(data?.map(({ id, name }) => [id, name]));
  return {
    isPending,
    nameOf: (account = "") =>
      names.get(account) ??
      intl.formatMessage({ id: data ? "activityNobody" : "activitySomebody" }),
  };
}

function Timeline() {
  const { live } = useInside();
  const lost = useLost(live);
  const list = useInfiniteQuery(activity);
  const { data: since } = useQuery(news);
  const { nameOf, isPending } = useNames();
  const say = useProblemText();
  const { data, error, hasNextPage } = list;
  const entries = join(data?.pages.map((page) => page.entries) ?? [], since ?? [], !hasNextPage);
  const damaged = data?.pages[0]?.damaged_lines ?? 0;
  const again = () => void (list.isFetchNextPageError ? list.fetchNextPage() : list.refetch());
  const problem = error && (
    <>
      <Problem>{say(error)}</Problem>
      <Button look="quiet" busy={list.isFetching} onClick={again}>
        <FormattedMessage id="tryAgain" />
      </Button>
    </>
  );
  const isShown = data && !isPending;
  return (
    <Page title="navActivity" intro="activityIntro">
      <section className="grid justify-items-start gap-5">
        {!list.isFetchNextPageError && problem}
        {isShown && (lost || (error && !list.isFetchNextPageError)) && (
          <p className="text-soft">
            <FormattedMessage
              id="lastKnown"
              values={{ ago: <Ago since={new Date(list.dataUpdatedAt).toISOString()} /> }}
            />
          </p>
        )}
        {isShown && data.pages[0]?.host_unavailable && (
          <Problem>
            <FormattedMessage id="activityIncomplete" />
          </Problem>
        )}
        {isShown && damaged > 0 && (
          <p className="text-soft">
            <FormattedMessage id="activityDamaged" values={{ count: damaged }} />
          </p>
        )}
        {isShown && entries.length === 0 && !data.pages[0]?.host_unavailable && (
          <p className="text-soft">
            <FormattedMessage id="activityNone" />
          </p>
        )}
        {isShown && <Days entries={entries} nameOf={nameOf} />}
        {list.isFetchNextPageError && problem}
        {isShown && hasNextPage && !list.isFetchNextPageError && (
          <Button
            look="quiet"
            busy={list.isFetchingNextPage}
            onClick={() => !list.isFetching && void list.fetchNextPage()}
          >
            <FormattedMessage id="activityOlder" />
          </Button>
        )}
        {!isShown && !error && <Placeholder />}
      </section>
    </Page>
  );
}

function Days({ entries, nameOf }: { entries: ActivityEntry[]; nameOf: NameOf }) {
  const intl = useIntl();
  const days: { day: string; entries: ActivityEntry[] }[] = [];
  for (const entry of entries) {
    const day = intl.formatDate(entry.at, { dateStyle: "full" });
    const last = days.at(-1);
    if (last?.day === day) last.entries.push(entry);
    else days.push({ day, entries: [entry] });
  }
  return days.map(({ day, entries: [first, ...rest] }) => (
    // A day can come twice, when the clock of the server jumped.
    <div key={first?.id} className="w-full">
      <h2 className="text-base text-soft first-letter:uppercase">{day}</h2>
      <ul>
        {first && <Row entry={first} nameOf={nameOf} />}
        {rest.map((entry) => (
          <Row key={entry.id} entry={entry} nameOf={nameOf} />
        ))}
      </ul>
    </div>
  ));
}

function Row({ entry, nameOf }: { entry: ActivityEntry; nameOf: NameOf }) {
  const intl = useIntl();
  const { at, by, change, job } = entry;
  const end = change ? <ChangeEnd change={change} nameOf={nameOf} /> : job && jobEnd(job);
  return (
    <li className="grid gap-1 border-b border-line py-4 wrap-anywhere">
      <p className="text-lg font-semibold">
        {change ? (
          <ChangeTitle change={change} nameOf={nameOf} />
        ) : job ? (
          <JobTitle job={job} />
        ) : (
          <Unknown what={entry.id} />
        )}
      </p>
      {end && <p>{end}</p>}
      <p className="text-sm text-soft">
        <time dateTime={at}>{intl.formatTime(at)}</time>
        {by && (
          <>
            {" · "}
            <By by={by} nameOf={nameOf} />
          </>
        )}
      </p>
    </li>
  );
}

const accountID = /^[A-Z2-7]{26}$/;

function By({ by, nameOf }: { by: string; nameOf: NameOf }) {
  switch (by) {
    case "setup-code":
      return <FormattedMessage id="activityBySetupCode" />;
    case "root":
      return <FormattedMessage id="activityByRoot" />;
    default: {
      const name = accountID.test(by) ? nameOf(by) : harmless(by);
      return <FormattedMessage id="activityBy" values={{ name }} />;
    }
  }
}

function ChangeTitle({ change, nameOf }: { change: Change; nameOf: NameOf }) {
  const { action, result, details = {} } = change;
  const name = nameOf(details["account"]);
  const version = harmless(details["version"] ?? "");
  switch (action) {
    case "claim-server":
      return <FormattedMessage id="activitySetup" />;
    case "add-admin":
      return <FormattedMessage id="activityAdminNew" values={{ name }} />;
    case "change-password":
      return <FormattedMessage id="activityAdminPhrase" values={{ name }} />;
    case "remove-admin":
      return <FormattedMessage id="activityAdminGone" values={{ name }} />;
    case "reset-admins":
      return <FormattedMessage id="activityAdminsReset" />;
    case "start":
      if (result === "damaged") return <FormattedMessage id="activityStartDamaged" />;
      break;
    case "approve-update":
      return version ? (
        <FormattedMessage id="activityUpdateApproved" values={{ version }} />
      ) : (
        <FormattedMessage id="activityUpdateList" />
      );
    case "start-update":
      if (version) return <FormattedMessage id="activityUpdateStart" values={{ version }} />;
      break;
    case "update-acasa": {
      const { from, to } = details;
      if (from && to)
        return (
          <FormattedMessage
            id="activityUpdate"
            values={{ from: harmless(from), to: harmless(to) }}
          />
        );
      break;
    }
    default: // a newer version knows more
  }
  return <Unknown what={action} />;
}

/** What a newer version wrote. */
const Unknown = ({ what }: { what: string }) => (
  <FormattedMessage id="activityUnknown" values={{ action: harmless(what) }} />
);

/** Nothing for a change that simply worked. */
function ChangeEnd({ change, nameOf }: { change: Change; nameOf: NameOf }): ReactNode {
  const { action, result, details = {} } = change;
  const { from, more, "claimed-admin": claimed } = details;
  switch (result) {
    case "done":
      return null;
    case "started":
      return <FormattedMessage id="activityStarted" />;
    case "failed":
      return action === "update-acasa" && from ? (
        <FormattedMessage id="activityUpdateFailed" values={{ from: harmless(from) }} />
      ) : (
        <FormattedMessage id="activityFailed" />
      );
    case "refused":
    case "locked":
      return (
        <>
          <FormattedMessage id={result === "locked" ? "activityLocked" : "activityRefused"} />
          {claimed && (
            <>
              {" · "}
              <FormattedMessage id="activityWrongFor" values={{ name: nameOf(claimed) }} />
            </>
          )}
          {more && (
            <span className="block text-soft">
              <FormattedMessage id="activityMore" />
            </span>
          )}
        </>
      );
    case "damaged":
      if (action === "start") return null; // the title says it
      break;
    default: // a newer version knows more
  }
  return <FormattedMessage id="activityResult" values={{ result: harmless(result) }} />;
}

// Each kind of task brings its own words.
const JobTitle = ({ job: { kind, subject } }: { job: Job }) =>
  kind === "update-acasa" ? (
    <FormattedMessage id="activityTaskUpdate" />
  ) : (
    <FormattedMessage
      id="activityTask"
      values={{ kind: harmless(kind), subject: harmless(subject) }}
    />
  );

function jobEnd({ state }: Job): ReactNode {
  switch (state) {
    case "done":
      return null;
    case "failed":
      return <FormattedMessage id="activityFailed" />;
    case "interrupted":
      return <FormattedMessage id="activityInterrupted" />;
    default:
      return <FormattedMessage id="activityRunning" />;
  }
}

/** Shaped like the list. */
function Placeholder() {
  const intl = useIntl();
  return (
    <output aria-label={intl.formatMessage({ id: "activityLoading" })} className="block w-full">
      {[1, 2, 3].map((n) => (
        <span key={n} className="grid gap-2 border-b border-line py-4">
          <span className="h-6 w-56 max-w-full rounded-field bg-card" />
          <span className="h-4 w-40 max-w-full rounded-field bg-card" />
        </span>
      ))}
    </output>
  );
}
