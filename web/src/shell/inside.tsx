import { createContext, use } from "react";

import type { Account } from "../api";
import type { Live } from "../features/live/live";

/** What every page inside knows: who is here, and the live connection. */
export const Inside = createContext<{ person: Account; live: Live } | null>(null);

export function useInside() {
  const inside = use(Inside);
  if (!inside) throw new Error("this page is only for people who are signed in");
  return inside;
}
