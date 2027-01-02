import { QueryObserver } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import type { Account, ActivityEntry, Job, Updates } from "../../api";
import { client } from "../../api/client.gen";
import { ACTIVITY, me, newQueries, news, updates } from "../../server";
import { join } from "../activity/timeline";
import { storeApps } from "../apps/queries";
import type { News } from "./connection";
import { Live, showAppJob } from "./live";

const ana: Account = {
  id: "ana",
  name: "ana",
  role: "admin",
  created_at: "2026-12-24T12:00:00Z",
  must_change_password: false,
};
const change = (result: string): ActivityEntry => ({
  id: "change-5",
  at: "2026-12-25T12:00:00.000Z",
  change: { action: "test", result, version: "1.0.0" },
});
const job = (done: number, state: Job["state"] = "running"): Job => ({
  id: "1",
  kind: "update-acasa",
  subject: "acasa",
  state,
  step: "downloading",
  done,
  total: 3,
  created_at: "2026-12-24T12:00:00Z",
});
const status = (of?: Job): Updates => ({
  installed: "v1.0.0",
  looks: "daily",
  now: "2026-12-24T12:00:00Z",
  overdue: false,
  withdrawn: false,
  ...(of && { job: of }),
});

let live: Live;
/** The answers that the server still owes, the oldest first. */
let owed: ((answer: unknown) => void)[];
const hear = (event: News["event"]) => live.hear({ who: "ana", event });
const shown = () => live.queries.getQueryData(updates.queryKey)?.job?.done;

beforeEach(() => {
  owed = [];
  client.setConfig({ baseUrl: "http://acasa.test" }); // Node needs whole addresses
  vi.stubGlobal(
    "fetch",
    () => new Promise((done) => owed.push((answer) => done(Response.json(answer)))),
  );
  live = new Live(newQueries());
  live.queries.setQueryData(me.queryKey, ana);
});
afterEach(() => {
  vi.unstubAllGlobals();
});

test("an answer from before the last news doesn't take the progress back", async () => {
  const asked = live.queries.fetchQuery(updates);
  await vi.waitFor(() => expect(owed).toHaveLength(1));
  hear({ type: "job", job: job(2) });
  owed[0]?.(status(job(0)));
  await asked;
  expect(shown()).toBe(2);
});

test("an answer from after the last news counts", async () => {
  hear({ type: "job", job: job(1) });
  const asked = live.queries.fetchQuery(updates);
  await vi.waitFor(() => expect(owed).toHaveLength(1));
  owed[0]?.(status(job(2)));
  await asked;
  expect(shown()).toBe(2);
});

test("a job that ends during the answer is asked for again", async () => {
  const asked = live.queries.fetchQuery(updates);
  await vi.waitFor(() => expect(owed).toHaveLength(1));
  hear({ type: "job", job: job(3, "done") });
  owed[0]?.(status(job(2)));
  await vi.waitFor(() => expect(owed).toHaveLength(2));
  owed[1]?.(status());
  await asked;
  expect(shown()).toBeUndefined();
});

test("a status that was sent late doesn't take the progress back", () => {
  live.queries.setQueryData(updates.queryKey, status(job(0)));
  hear({ type: "job", job: job(2) });
  hear({ type: "updates", updates: { ...status(job(0)), overdue: true } });
  expect(shown()).toBe(2);
  expect(live.queries.getQueryData(updates.queryKey)?.overdue).toBe(true);
});

test("what the server missed can't stay hidden behind old news", () => {
  const { queries } = live;
  queries.setQueryData([ACTIVITY], "the pages");
  hear({ type: "ready" });
  hear({ type: "activity", activity: change("started") });
  expect(queries.getQueryData(news.queryKey)).toHaveLength(1);

  // acasa-hostd stopped before it could tell the end. Now it is back.
  hear({ type: "activity" });
  expect(queries.getQueryState([ACTIVITY])?.isInvalidated).toBe(true);
  const [entry] = join([[change("done")]], queries.getQueryData(news.queryKey) ?? [], true);
  expect(entry?.change?.result).toBe("done");
});

test("missing changes empty the timeline, and leave the progress alone", () => {
  const { queries } = live;
  queries.setQueryData(updates.queryKey, status(job(0)));
  hear({ type: "job", job: job(2) });
  hear({ type: "activity", activity: change("started") });
  hear({ type: "activity" });
  expect(queries.getQueryData(news.queryKey)).toEqual([]);
  hear({ type: "updates", updates: status(job(0)) });
  expect(shown()).toBe(2);

  // The next news of the job are in both places again.
  hear({ type: "job", job: job(3) });
  expect(shown()).toBe(3);
  expect(queries.getQueryData(news.queryKey)?.map(({ id }) => id)).toEqual(["job-1"]);
});

test("the store shows a job of an app at once, and asks again at its end", () => {
  const kuma = { id: "uptime-kuma", state: "not_installed" };
  const store = () => live.queries.getQueryState<{ apps: { job?: Job }[] }>(["store-apps"]);
  live.queries.setQueryData(["store-apps"], { apps: [kuma], offers: "ready" });
  const install = { ...job(0), kind: "install-app", subject: "app:uptime-kuma" };
  hear({ type: "job", job: install });
  expect(store()?.data?.apps[0]?.job?.state).toBe("running");
  // News of an older job doesn't hide it.
  hear({ type: "job", job: { ...install, id: "0", created_at: "2026-12-23T12:00:00Z" } });
  expect(store()?.data?.apps[0]?.job?.id).toBe("1");
  const done: Job = { ...install, state: "done" };
  live.queries.setQueryData(["store-apps"], { apps: [{ ...kuma, job: done }], offers: "ready" });
  hear({ type: "job", job: done });
  expect(store()?.isInvalidated).toBe(true);
  // The answer that started the job arrives last.
  showAppJob(live.queries, install);
  expect(store()?.data?.apps[0]?.job?.state).toBe("done");
});

test("an answer that doesn't know the job yet doesn't hide it", async () => {
  const kuma = { id: "uptime-kuma", state: "not_installed" };
  const stop = new QueryObserver(live.queries, storeApps).subscribe(() => undefined);
  await vi.waitFor(() => expect(owed).toHaveLength(1));
  live.queries.setQueryData(["store-apps"], { apps: [kuma], offers: "ready" });
  const install = { ...job(0), kind: "install-app", subject: "app:uptime-kuma" };
  hear({ type: "job", job: install });
  await vi.waitFor(() => expect(owed).toHaveLength(2)); // it asks again
  owed[0]?.({ apps: [kuma], offers: "ready" });
  owed[1]?.({ apps: [{ ...kuma, job: install, state: "unfinished" }], offers: "ready" });
  const now = () =>
    live.queries.getQueryData<{ apps: { state: string; job?: Job }[] }>(["store-apps"])?.apps[0];
  const seen = new Set<string | undefined>();
  await vi.waitFor(() => {
    seen.add(now()?.job?.state);
    expect(now()?.state).toBe("unfinished");
  });
  expect([...seen]).toEqual(["running"]);
  stop();
});
