import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import type { ActivityEntry } from "../../api";
import { ACTIVITY, me, metrics, news as latest, people } from "../../server";
import { Connection, type News, type Wish } from "./connection";

/** Short breaks are normal, for example while the server restarts. */
const PATIENCE = 4000;

/** Keeps this tab up to date for as long as somebody is signed in. */
export class Live {
  private send: ((wish: Wish) => void) | undefined;
  private lost = false;
  /** Whose data this tab holds: an ID, null for nobody, undefined before the first answer. */
  private person: string | null | undefined;
  private role = "";
  private worry: ReturnType<typeof setTimeout> | undefined;
  private readonly listeners = new Set<() => void>();
  readonly queries: QueryClient;

  constructor(queries: QueryClient) {
    this.queries = queries;
    queries.getQueryCache().subscribe(({ type, query }) => {
      if (type === "updated" && query.queryKey[0] === me.queryKey[0]) this.forget();
    });
  }

  /** Nothing of one person stays for the next one, however the change happened. */
  private forget() {
    const now = this.queries.getQueryData(me.queryKey);
    if (now === undefined) return;
    const [person, role] = [now?.id ?? null, now?.role ?? ""];
    if (person === this.person && role === this.role) return;
    const isFirst = this.person === undefined;
    this.person = person;
    this.role = role;
    if (person === null) this.setLost(false);
    if (!isFirst)
      this.queries.removeQueries({ predicate: (q) => q.queryKey[0] !== me.queryKey[0] });
  }

  start(who: string) {
    this.send ??= this.open();
    this.send({ who });
  }

  /** Ends the connection of every tab. Only for signing out: the tabs share the cookie. */
  stop() {
    this.send?.({ who: null });
  }

  private open(): (wish: Wish) => void {
    if (typeof SharedWorker === "undefined") {
      const own = new Connection((news) => this.hear(news));
      return ({ who }) => (who === null ? own.stop() : own.start(who, (news) => this.hear(news)));
    }
    const worker = new SharedWorker(new URL("./worker.ts", import.meta.url), { type: "module" });
    worker.port.addEventListener("message", ({ data }: MessageEvent<News>) => this.hear(data));
    worker.port.start();
    return (wish) => worker.port.postMessage(wish);
  }

  hear({ who, event }: News) {
    if (!this.person) return;
    if (who !== this.person) {
      // Somebody else is signed in now, or this connection is an old one.
      if (event.type === "ready") void this.queries.invalidateQueries({ queryKey: me.queryKey });
      return;
    }
    switch (event.type) {
      case "ready":
        this.setLost(false);
        this.queries.setQueryData(latest.queryKey, []);
        // Something may have changed in the meantime.
        void this.queries.invalidateQueries({
          predicate: ({ queryKey: [key] }) =>
            key !== metrics.queryKey[0] && key !== latest.queryKey[0],
        });
        break;
      case "metrics":
        if ("metrics" in event && event.metrics)
          this.queries.setQueryData(metrics.queryKey, event.metrics);
        break;
      case "job":
        if ("job" in event && event.job && this.role === "admin") {
          const { job } = event;
          this.happened({ id: `job-${job.id}`, at: job.created_at, job });
        }
        break;
      case "activity":
        if ("activity" in event && event.activity) {
          this.happened(event.activity);
          // It may be about somebody new.
          void this.queries.invalidateQueries({ queryKey: people.queryKey });
        } else {
          void this.queries.invalidateQueries({ queryKey: [ACTIVITY] });
        }
        break;
      case "lost":
        this.worry ??= setTimeout(() => this.setLost(true), PATIENCE);
        // Perhaps the session has ended, and not the connection.
        void this.queries.invalidateQueries({ queryKey: me.queryKey });
        break;
      default: // a newer server knows more events
    }
  }

  private happened(entry: ActivityEntry) {
    this.queries.setQueryData(latest.queryKey, (before = []) => [
      entry,
      ...before.filter(({ id }) => id !== entry.id),
    ]);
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
