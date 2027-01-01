// Minimal queries & helpers needed before signing in (keeps the first-visit bundle small).
import { QueryClient, queryOptions } from "@tanstack/react-query";

import {
  type Account,
  type ActivityEntry,
  getHttps,
  getMe,
  getSetup,
  type Job,
  type Metrics,
  type Problem,
} from "./api";
import { client } from "./api/client.gen";

client.setConfig({ throwOnError: true });

/** Why a request failed. The code is one of the server's, or "offline". */
export class Refused extends Error {
  readonly code: string;
  readonly wait: number;

  constructor(code: string, wait = 0) {
    super(code);
    this.code = code;
    this.wait = wait;
  }
}

function isProblem(error: unknown): error is Problem {
  return (
    typeof error === "object" && error !== null && "code" in error && typeof error.code === "string"
  );
}

/** Waits for an answer, and turns every kind of failure into a Refused. */
export async function ask<T>(request: Promise<{ data?: T | undefined }>): Promise<T> {
  try {
    const { data } = await request;
    if (data !== undefined) return data;
  } catch (error) {
    if (isProblem(error)) throw new Refused(error.code, error.retry_after_seconds);
    // A TypeError is how fetch says that nobody answered.
    throw new Refused(error instanceof TypeError ? "offline" : "internal_error");
  }
  throw new Refused("internal_error"); // a success always has a body
}

/** The person who is signed in, or null. */
export const me = queryOptions<Account | null>({
  queryKey: ["me"],
  queryFn: async () => {
    try {
      return await ask(getMe());
    } catch (error) {
      if (error instanceof Refused && error.code === "signed_out") return null;
      throw error;
    }
  },
});

export const setup = queryOptions({ queryKey: ["setup"], queryFn: () => ask(getSetup()) });

/** Browser HTTPS posture and request security status. */
export const httpsStatus = queryOptions({
  queryKey: ["https-status"],
  queryFn: () => ask(getHttps()),
});

/** The first part of the key of everything that the timeline asks for. */
export const ACTIVITY = "activity";

/** Maximum alerts returned by the inbox endpoint without paging. */
export const ALERT_LIST_LIMIT = 200;

/** What happened since the timeline was asked for. Only the live connection writes it. */
export const news = queryOptions<ActivityEntry[]>({
  queryKey: ["news"],
  queryFn: () => [],
  staleTime: Infinity,
  gcTime: Infinity,
});

/** The newest numbers. Only the live connection writes them. */
export const metrics = queryOptions<Metrics | null>({
  queryKey: ["metrics"],
  queryFn: () => null,
  staleTime: Infinity,
});

/** The newest news of the job that updates acasa. Only the live connection writes it. */
export const updateJob = queryOptions<Job | null>({
  queryKey: ["update-job"],
  queryFn: () => null,
  staleTime: Infinity,
  gcTime: Infinity,
});

export const newQueries = () =>
  new QueryClient({
    defaultOptions: {
      queries: {
        // Changes arrive through the live connection, so nothing gets old by itself.
        staleTime: Infinity,
        retry: false,
        networkMode: "always", // the server can be reachable without the internet
      },
      mutations: { networkMode: "always" },
    },
  });
