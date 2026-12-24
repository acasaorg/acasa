import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { me, metrics } from "../../server";
import { Connection, type News, type Wish } from "./connection";

/** Short breaks are normal, for example while the server restarts. */
const PATIENCE = 4000;

/** Keeps this tab up to date for as long as somebody is signed in. */
export class Live {
  private send: ((wish: Wish) => void) | undefined;
  private lost = false;
  private listening = false;
  private worry: ReturnType<typeof setTimeout> | undefined;
  private readonly listeners = new Set<() => void>();
  readonly queries: QueryClient;

  constructor(queries: QueryClient) {
    this.queries = queries;
  }

  start() {
    this.listening = true;
    this.send ??= this.open();
    this.send("start");
  }

  /** Ends the connection of every tab. Only for signing out: the tabs share the cookie. */
  stop() {
    this.listening = false;
    this.send?.("stop");
    this.setLost(false);
  }

  private open(): (wish: Wish) => void {
    if (typeof SharedWorker === "undefined") {
      const own = new Connection((news) => this.hear(news));
      return (wish) => (wish === "start" ? own.start((news) => this.hear(news)) : own.stop());
    }
    const worker = new SharedWorker(new URL("./worker.ts", import.meta.url), { type: "module" });
    worker.port.addEventListener("message", ({ data }: MessageEvent<News>) => this.hear(data));
    worker.port.start();
    return (wish) => worker.port.postMessage(wish);
  }

  hear(news: News) {
    if (!this.listening) return;
    switch (news.type) {
      case "ready":
        this.setLost(false);
        // Something may have changed in the meantime.
        void this.queries.invalidateQueries({
          predicate: (q) => q.queryKey[0] !== metrics.queryKey[0],
        });
        break;
      case "metrics":
        if ("metrics" in news && news.metrics)
          this.queries.setQueryData(metrics.queryKey, news.metrics);
        break;
      case "lost":
        this.worry ??= setTimeout(() => this.setLost(true), PATIENCE);
        // Perhaps the session has ended, and not the connection.
        void this.queries.invalidateQueries({ queryKey: me.queryKey });
        break;
      default: // a newer server knows more events
    }
  }

  private setLost(lost: boolean) {
    clearTimeout(this.worry);
    this.worry = undefined;
    if (this.lost === lost) return;
    this.lost = lost;
    for (const listener of this.listeners) listener();
  }

  readonly subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  readonly isLost = () => this.lost;
}

/** Whether the server has been silent for a while. */
export const useLost = (live: Live) => useSyncExternalStore(live.subscribe, live.isLost);
