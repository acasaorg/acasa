import { useSyncExternalStore } from "react";

const MAX_SAMPLES = 30;

let lastAt = "";
let samples: number[] = [];
const listeners = new Set<() => void>();

function notify() {
  for (const listener of listeners) listener();
}

/** Appends a live SSE CPU sample to the in-memory rolling sparkline buffer. */
export function recordCpuSample(at: string, percent: number | undefined) {
  if (percent === undefined || !Number.isFinite(percent) || at === lastAt) return;
  lastAt = at;
  samples = [...samples.slice(-(MAX_SAMPLES - 1)), percent];
  notify();
}

/** Clears rolling telemetry samples when switching accounts or signing out. */
export function clearCpuHistory() {
  if (samples.length === 0 && lastAt === "") return;
  lastAt = "";
  samples = [];
  notify();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useCpuHistory(): number[] {
  return useSyncExternalStore(subscribe, () => samples);
}
