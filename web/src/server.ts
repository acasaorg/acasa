// Everything the signed-in pages ask the server.
import { queryOptions } from "@tanstack/react-query";

import {
  getBackupsStatus,
  getHostNetwork,
  getMyPreferences,
  getRemoteAccessConfig,
  getRemoteAccessStatus,
  getServerSettings,
  getSystemSpecs,
  getUpdates,
  listAccounts,
  listAlerts,
  listApps,
  listDisks,
  listNotificationChannels,
} from "./api";
import { ALERT_LIST_LIMIT, ask, updateJob } from "./core-server";

export {
  ACTIVITY,
  ALERT_LIST_LIMIT,
  ask,
  httpsStatus,
  me,
  metrics,
  newQueries,
  news,
  Refused,
  setup,
  updateJob,
} from "./core-server";

/** Server-wide appearance & identity settings. */
export const serverSettings = queryOptions({
  queryKey: ["server-settings"],
  queryFn: () => ask(getServerSettings()),
});

/** Signed-in account's persisted UI and Home layout preferences. */
export const myPreferences = queryOptions({
  queryKey: ["my-preferences"],
  queryFn: () => ask(getMyPreferences()),
});

/** Apps visible to the signed-in person. */
export const appsList = queryOptions({
  queryKey: ["apps"],
  queryFn: () => ask(listApps()),
});

/** Physical disks detected on the server. Admins only. */
export const disks = queryOptions({
  queryKey: ["disks"],
  queryFn: () => ask(listDisks()),
});

/** Host network interfaces, hostname and mDNS address. Admins only. */
export const hostNetwork = queryOptions({
  queryKey: ["host-network"],
  queryFn: () => ask(getHostNetwork()),
});

/** Verified backup summary for the Home Backups widget. Admins only. */
export const backupsStatus = queryOptions({
  queryKey: ["backups-status"],
  queryFn: () => ask(getBackupsStatus()),
});

/** Remote access connection status and reachable addresses. */
export const remoteAccessStatus = queryOptions({
  queryKey: ["remote-access-status"],
  queryFn: () => ask(getRemoteAccessStatus()),
});

/** Admin remote access configuration, provider options, and sign-in link. */
export const remoteAccessConfig = queryOptions({
  queryKey: ["remote-access-config"],
  queryFn: () => ask(getRemoteAccessConfig()),
});

/** Host hardware, operating system, and uptime specifications. */
export const systemSpecs = queryOptions({
  queryKey: ["system-specs"],
  queryFn: () => ask(getSystemSpecs()),
});

/** Everybody who uses the server. Only for admins. */
export const people = queryOptions({ queryKey: ["people"], queryFn: () => ask(listAccounts()) });

/** What an admin may know about new versions of acasa. */
export const updates = queryOptions({
  queryKey: ["updates"],
  queryFn: async ({ client: queries }) => {
    for (;;) {
      const before = queries.getQueryData(updateJob.queryKey);
      const answer = await ask(getUpdates());
      const job = queries.getQueryData(updateJob.queryKey);
      if (!job || job === before) return answer;
      // News came while the server answered, so the answer may be older. Nothing
      // would correct it while a download stands still.
      if (job.state === "running") return { ...answer, job };
    }
  },
});

/** Alert inbox and unread count visible to the signed-in person. */
export const alerts = queryOptions({
  queryKey: ["alerts"],
  queryFn: () => ask(listAlerts({ query: { limit: ALERT_LIST_LIMIT } })),
});

/** Configured notification channels without secrets. Admins only. */
export const notificationChannels = queryOptions({
  queryKey: ["notification-channels"],
  queryFn: () => ask(listNotificationChannels()),
});
