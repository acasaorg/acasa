import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import type {
  ActivityEntry,
  Alert,
  AlertList,
  Job,
  StoreAppDetail,
  StoreApps,
  Updates,
} from "../../api";
import {
  ACTIVITY,
  ALERT_LIST_LIMIT,
  me,
  metrics,
  news as latest,
  updateJob,
} from "../../core-server";
import { clearCpuHistory, recordCpuSample } from "../metrics/history";
import { Connection, type News, type Wish } from "./connection";

const peopleKey = ["people"] as const;
const updatesKey = ["updates"] as const;
const alertsKey = ["alerts"] as const;
const remoteStatusKey = ["remote-access-status"] as const;
const remoteConfigKey = ["remote-access-config"] as const;
const storeKey = ["store-apps"] as const;
const storeAppKey = ["store-app"] as const;
const appsKey = ["apps"] as const;
const appJobs = new Set(["install-app", "start-app", "stop-app", "remove-app", "delete-app"]);

/** Short breaks are normal, for example while the server restarts. */
const PATIENCE = 4000;

/** An update never takes longer. After that, a lost connection means something else. */
export const LONGEST_UPDATE = 10 * 60_000;

/** The store shows at once that something happens with an app. */
export function showAppJob(queries: QueryClient, job: Job) {
  const id = job.subject.replace(/^app:/, "");
  // The answer that starts a job can arrive after the news that it has ended.
  const isNews = (old: Job | undefined) =>
    !old || (old.id === job.id ? old.state === "running" : old.created_at <= job.created_at);
  queries.setQueryData<StoreApps>(
    storeKey,
    (old) =>
      old && {
        ...old,
        apps: old.apps.map((a) => (a.id === id && isNews(a.job) ? { ...a, job } : a)),
      },
  );
  queries.setQueryData<StoreAppDetail>([...storeAppKey, id], (old) =>
    old && isNews(old.job) ? { ...old, job } : old,
  );
  // An answer that is on its way may not know the job yet.
  for (const queryKey of [storeKey, [...storeAppKey, id]])
    void queries.invalidateQueries({ queryKey });
}

/** Keeps this tab up to date for as long as somebody is signed in. */
export class Live {
  private send: ((wish: Wish) => void) | undefined;
  private lost = false;
  /** When the server said that it is being replaced, or 0. */
  private updatingSince = 0;
  private away = false;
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
    if (!isFirst) {
      clearCpuHistory();
      this.queries.removeQueries({ predicate: (q) => q.queryKey[0] !== me.queryKey[0] });
    }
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
        if ("metrics" in event && event.metrics) {
          recordCpuSample(event.metrics.at, event.metrics.cpu_percent);
          this.queries.setQueryData(metrics.queryKey, event.metrics);
        }
        break;
      case "job":
        if ("job" in event && event.job) {
          const { job } = event;
          if (this.role === "admin") {
            this.happened({ id: `job-${job.id}`, at: job.created_at, job });
          }
          this.hearJob(job);
        }
        break;
      case "activity":
        if ("activity" in event && event.activity) {
          this.happened(event.activity);
          // It may be about somebody new.
          void this.queries.invalidateQueries({ queryKey: peopleKey });
        } else {
          // Some are missing, so what was heard before may be out of date.
          this.queries.setQueryData(latest.queryKey, []);
          void this.queries.invalidateQueries({ queryKey: [ACTIVITY] });
        }
        break;
      case "alert":
        if ("alert" in event && event.alert) {
          this.hearAlert(event.alert);
        } else {
          void this.queries.invalidateQueries({ queryKey: alertsKey });
        }
        break;
      case "updates":
        if ("updates" in event && event.updates) this.hearUpdates(event.updates);
        break;
      case "updating":
        this.updatingSince = "updating_to" in event && event.updating_to ? Date.now() : 0;
        break;
      case "apps":
        // An admin also hears the end of the job, and that comes later.
        if (this.role !== "admin") this.appsChanged();
        break;
      case "remote_access":
        void this.queries.invalidateQueries({ queryKey: remoteStatusKey });
        void this.queries.invalidateQueries({ queryKey: remoteConfigKey });
        break;
      case "lost":
        if (Date.now() - this.updatingSince < LONGEST_UPDATE) {
          this.away = true;
          this.changed();
        }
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

  /** The server can put this together before the last news of the job, and send it after them. */
  private hearUpdates(now: Updates) {
    this.queries.setQueryData<Updates>(updatesKey, (old) => {
      const isRunning = old?.job?.state === "running" || now.job?.state === "running";
      return old && isRunning ? { ...now, job: old.job } : now;
    });
  }

  private hearJob(job: Job) {
    if (appJobs.has(job.kind)) {
      if (job.state === "running") showAppJob(this.queries, job);
      else this.appsChanged();
      return;
    }
    if (job.kind !== "update-acasa") return;
    this.queries.setQueryData(updateJob.queryKey, job);
    if (job.state === "running")
      this.queries.setQueryData<Updates>(updatesKey, (old) => old && { ...old, job });
    else void this.queries.invalidateQueries({ queryKey: updatesKey });
  }

  private appsChanged() {
    for (const queryKey of [storeKey, storeAppKey, appsKey])
      void this.queries.invalidateQueries({ queryKey });
  }

  private hearAlert(incoming: Alert) {
    const existing = this.queries.getQueryData<AlertList>(alertsKey);
    if (!existing) {
      void this.queries.invalidateQueries({ queryKey: alertsKey });
      return;
    }
    const idx = existing.alerts.findIndex(({ id }) => id === incoming.id);
    if (idx >= 0) {
      const prev = existing.alerts[idx];
      const wasUnread = prev !== undefined && !prev.read_at;
      const isUnread = !incoming.read_at;
      const unread = Math.max(0, existing.unread + (isUnread ? 1 : 0) - (wasUnread ? 1 : 0));
      const nextAlerts = [...existing.alerts];
      nextAlerts[idx] = incoming;
      this.queries.setQueryData<AlertList>(alertsKey, { alerts: nextAlerts, unread });
      return;
    }
    const nextAlerts = [incoming, ...existing.alerts].slice(0, ALERT_LIST_LIMIT);
    const unread = existing.unread + (incoming.read_at ? 0 : 1);
    this.queries.setQueryData<AlertList>(alertsKey, { alerts: nextAlerts, unread });
  }

  private setLost(lost: boolean) {
    clearTimeout(this.worry);
    this.worry = undefined;
    if (this.lost === lost) return;
    this.lost = lost;
    this.changed();
  }

  private changed() {
    for (const listener of this.listeners) listener();
  }

  readonly subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  readonly isLost = () => this.lost;
  readonly isAway = () => this.away;
}

/** Whether acasa is being replaced right now. It stays so until the page loads again. */
export const useAway = (live: Live) => useSyncExternalStore(live.subscribe, live.isAway);

/** Whether the server has been silent for a while. */
export const useLost = (live: Live) => useSyncExternalStore(live.subscribe, live.isLost);
