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
  connection.start(() => {});
  connection.start(() => {});
  last().hear({ type: "ready" });
  last().hear(busy);
  const later: News[] = [];
  connection.start((n) => later.push(n));
  expect(FakeSource.all).toHaveLength(1);
  expect(later).toEqual([{ type: "ready" }, busy]);
  expect(news).toEqual([{ type: "ready" }, busy]);
});

test("connects again after a refusal, and leaves the rest to the browser", async () => {
  connection.start(() => {});
  last().hear({ type: "ready" });
  last().break(0); // the browser tries again by itself
  vi.advanceTimersByTime(60_000);
  expect(FakeSource.all).toHaveLength(1);
  last().break(2);
  await vi.advanceTimersByTimeAsync(3000);
  expect(FakeSource.all).toHaveLength(2);
  expect(news.filter((n) => n.type === "lost")).toHaveLength(2);
});

test("doesn't ask again when the session has ended", async () => {
  connection.start(() => {});
  status = 401;
  last().break(2);
  await vi.advanceTimersByTimeAsync(60_000);
  expect(FakeSource.all).toHaveLength(1);
  expect(news.at(-1)).toEqual({ type: "lost" });
  connection.start(() => {}); // somebody signed in
  expect(FakeSource.all).toHaveLength(2);
});

test("nobody connects after signing out, and old numbers are forgotten", async () => {
  connection.start(() => {});
  last().hear(busy);
  last().break(2);
  connection.stop();
  await vi.advanceTimersByTimeAsync(60_000);
  expect(FakeSource.all).toHaveLength(1);
  const later: News[] = [];
  connection.start((n) => later.push(n));
  expect(FakeSource.all).toHaveLength(2);
  expect(later).toEqual([]);
});
