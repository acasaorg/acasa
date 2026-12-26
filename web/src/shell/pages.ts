import type { Account } from "../api";
import type { TextId } from "../texts/texts";

type PageLink = {
  to:
    | "/"
    | "/people"
    | "/storage"
    | "/updates"
    | "/activity"
    | "/alerts"
    | "/alerts/channels"
    | "/account";
  text: TextId;
  /** Not in the navigation, which is full on a narrow phone. Reached via header, home or search. */
  isAside?: true;
};

/** The pages that this person can open. The search shows all of them. */
export const pagesFor = (person: Account): PageLink[] => [
  { to: "/", text: "navHome" },
  { to: "/alerts", text: "navAlerts", isAside: true },
  ...(person.role === "admin"
    ? ([
        { to: "/people", text: "navPeople" },
        { to: "/storage", text: "navStorage" },
        { to: "/updates", text: "navUpdates" },
        { to: "/alerts/channels", text: "navAlertChannels", isAside: true },
        { to: "/activity", text: "navActivity", isAside: true },
      ] as const)
    : []),
  { to: "/account", text: "navAccount" },
];
