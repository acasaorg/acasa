import type { Account } from "../api";
import type { TextId } from "../texts/texts";

type PageLink = {
  to: "/" | "/people" | "/storage" | "/updates" | "/activity" | "/account";
  text: TextId;
  /** Not in the navigation, which is full on a narrow phone. The home page links to it. */
  isAside?: true;
};

/** The pages that this person can open. The search shows all of them. */
export const pagesFor = (person: Account): PageLink[] => [
  { to: "/", text: "navHome" },
  ...(person.role === "admin"
    ? ([
        { to: "/people", text: "navPeople" },
        { to: "/storage", text: "navStorage" },
        { to: "/updates", text: "navUpdates" },
        { to: "/activity", text: "navActivity", isAside: true },
      ] as const)
    : []),
  { to: "/account", text: "navAccount" },
];
