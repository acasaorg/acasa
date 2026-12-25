import type { Account } from "../api";
import type { TextId } from "../texts/texts";

type PageLink = { to: "/" | "/people" | "/updates" | "/account"; text: TextId };

/** The pages that this person can open. The navigation and the search show them. */
export const pagesFor = (person: Account): PageLink[] => [
  { to: "/", text: "navHome" },
  ...(person.role === "admin"
    ? ([
        { to: "/people", text: "navPeople" },
        { to: "/updates", text: "navUpdates" },
      ] as const)
    : []),
  { to: "/account", text: "navAccount" },
];
