import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { Connection, type News } from "./connection";

/** A connection that the test controls. */
class FakeSource extends EventTarget {
  static readonly CLOSED = 2;
  static all: FakeSource[] = [];
  readyState = 0;
  constructor() {
    super();
    FakeSource.all.push(this);
  }
  close() {
    this.readyState = 2;
  }
  hear(event: object) {
    this.readyState = 1;
    this.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(event) }));
  }
  break(state: number) {
    this.readyState = state;
    this.dispatchEvent(new Event("error"));
  }
}

const busy = { type: "metrics", metrics: { at: "2026-12-24T12:00:00.000Z", cpu_percent: 5 } };
let status: number;
let news: News[];
let connection: Connection;
const ready = (who: string) => ({ type: "ready", account_id: who });
const last = () => {
  const source = FakeSource.all.at(-1);
  if (!source) throw new Error("nobody connected");
  return source;
};

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("EventSource", FakeSource);
  status = 502;
  vi.stubGlobal("fetch", () => Promise.resolve({ status }));
  FakeSource.all = [];
  news = [];
  connection = new Connection((n) => news.push(n));
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

test("many tabs share one connection, and a new tab knows everything at once", () => {
  connection.start("ana", () => {});
  connection.start("ana", () => {});
  last().hear(ready("ana"));
  last().hear(busy);
  const later: News[] = [];
  connection.start("ana", (n) => later.push(n));
  expect(FakeSource.all).toHaveLength(1);
  expect(later).toEqual([
    { who: "ana", event: { type: "ready" } },
    { who: "ana", event: busy },
  ]);
  expect(news).toEqual([
    { who: "ana", event: ready("ana") },
    { who: "ana", event: busy },
  ]);
});

test("a new tab knows that acasa is being replaced, until that is over", () => {
  const heardBy = () => {
    const heard: string[] = [];
    connection.start("ana", ({ event }) => heard.push(event.type));
    return heard;
  };
  connection.start("ana", () => {});
  last().hear(ready("ana"));
  last().hear({ type: "updating", updating_to: "v2.0.0" });
  expect(heardBy()).toEqual(["ready", "updating"]);
  last().hear({ type: "updating", updating_to: "" }); // it doesn't happen after all
  expect(heardBy()).toEqual(["ready"]);
  last().hear({ type: "updating", updating_to: "v2.0.0" });
  last().break(0);
  last().hear(ready("ana")); // the new version answers
  expect(heardBy()).toEqual(["ready"]);
});

test("connects again after a refusal, and leaves the rest to the browser", async () => {
  connection.start("ana", () => {});
  last().hear(ready("ana"));
  last().break(0); // the browser tries again by itself
  vi.advanceTimersByTime(60_000);
  expect(FakeSource.all).toHaveLength(1);
  last().break(2);
  await vi.advanceTimersByTimeAsync(3000);
  expect(FakeSource.all).toHaveLength(2);
  expect(news.filter((n) => n.event.type === "lost")).toHaveLength(2);
});

test("doesn't ask again when the session has ended", async () => {
  connection.start("ana", () => {});
  status = 401;
  last().break(2);
  await vi.advanceTimersByTimeAsync(60_000);
  expect(FakeSource.all).toHaveLength(1);
  expect(news.at(-1)).toEqual({ who: "ana", event: { type: "lost" } });
  connection.start("ana", () => {}); // somebody signed in
  expect(FakeSource.all).toHaveLength(2);
});

test("nobody connects after signing out, and old numbers are forgotten", async () => {
  connection.start("ana", () => {});
  last().hear(busy);
  last().break(2);
  connection.stop();
  await vi.advanceTimersByTimeAsync(60_000);
  expect(FakeSource.all).toHaveLength(1);
  const later: News[] = [];
  connection.start("ana", (n) => later.push(n));
  expect(FakeSource.all).toHaveLength(2);
  expect(later).toEqual([]);
});

test("somebody else signs in, and gets a connection of their own", () => {
  connection.start("ana", () => {});
  const before = last();
  before.hear(ready("ana"));
  before.hear(busy);
  const ion: News[] = [];
  connection.start("ion", (n) => ion.push(n));
  expect(before.readyState).toBe(2);
  expect(FakeSource.all).toHaveLength(2);
  expect(ion).toEqual([]);
  last().hear(ready("ion"));
  expect(news.at(-1)).toEqual({ who: "ion", event: ready("ion") });
});

test("the server says whose news it is, also after the browser connected again", () => {
  connection.start("ana", () => {});
  last().hear(ready("ana"));
  last().hear(busy);
  last().break(0);
  last().hear(ready("ion")); // the cookie is another one now
  const ion: News[] = [];
  connection.start("ion", (n) => ion.push(n));
  expect(FakeSource.all).toHaveLength(1);
  expect(ion).toEqual([{ who: "ion", event: { type: "ready" } }]);
});
