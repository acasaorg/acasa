import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { startAppJob, type Job, type StoreAppSummary } from "../../api";
import { ask, Refused } from "../../server";
import type { TextId } from "../../texts/texts";
import { tell } from "../../ui/message";
import { showAppJob } from "../live/live";

export type Action = "install" | "start" | "stop" | "remove" | "update";

const words = new Map<string, { now: TextId; done: TextId }>([
  ["install-app", { now: "appInstalling", done: "appInstalled" }],
  ["start-app", { now: "appStarting", done: "appStarted" }],
  ["stop-app", { now: "appStopping", done: "appStopped" }],
  ["remove-app", { now: "appRemoving", done: "appRemoved" }],
  ["update-app", { now: "appUpdating", done: "appUpdated" }],
  ["delete-app", { now: "appDeleting", done: "appDeleted" }],
]);

/** What is done with an app right now, by anybody. */
export const workText = (job: Job | undefined) =>
  job?.state === "running" ? words.get(job.kind)?.now : undefined;

const states = new Map<string, TextId>([
  ["running", "appRunning"],
  ["stopped", "appStateStopped"],
  ["damaged", "appDamaged"],
  ["updating", "appUpdating"],
  ["update_stuck", "appUpdateStuck"],
  ["restoring", "appRestoring"],
  ["docker_unavailable", "appDockerUnavailable"],
]);

/** How an installed app is, in words. */
export const stateOf = (state: string): TextId => states.get(state) ?? "appStatusUnknown";

/** Does something with an app, and says at the bottom of the page when it is done. */
export function useAct(app: Pick<StoreAppSummary, "id" | "name" | "job"> | undefined) {
  const queries = useQueryClient();
  const [mine, setMine] = useState<string>();
  /** Follows a job of this app that the person has just started. */
  const follow = (begun: Job) => {
    setMine(begun.id);
    showAppJob(queries, begun);
  };
  const start = useMutation({
    mutationFn: (action: Action) =>
      ask(startAppJob({ path: { id: app?.id ?? "" }, body: { action } })),
    onMutate: () => setMine(undefined),
    onSuccess: follow,
  });

  const job = app?.job;
  const name = app?.name ?? "";
  const ended = job && job.id === mine && job.state === "done" ? words.get(job.kind) : undefined;
  useEffect(() => {
    if (ended) tell(ended.done, { name });
  }, [ended, name]);

  return {
    act: (action: Action) => {
      if (!start.isPending && job?.state !== "running") start.mutate(action);
    },
    follow,
    isStarting: start.isPending,
    /** Why it can't be done, or why the last task failed. */
    problem:
      start.error ?? (job?.state === "failed" ? new Refused(job.error_code ?? "") : undefined),
    isMine: start.error !== null || (job !== undefined && job.id === mine),
  };
}
