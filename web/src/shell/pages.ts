import type { Account } from "../api";
import type { TextId } from "../texts/texts";
import type { IconName } from "../ui/icons";

type PageLink = {
  to: "/" | "/apps" | "/storage" | "/people" | "/activity" | "/settings";
  text: TextId;
  icon: IconName;
  /** The bar of a phone has room for four. The settings lead to the others. */
  isOnPhone?: true;
  isForAdmins?: true;
};

const pages: PageLink[] = [
  { to: "/", text: "navHome", icon: "home", isOnPhone: true },
  { to: "/apps", text: "navApps", icon: "apps", isOnPhone: true },
  { to: "/storage", text: "navStorage", icon: "storage", isOnPhone: true, isForAdmins: true },
  { to: "/people", text: "navPeople", icon: "people", isForAdmins: true },
  { to: "/activity", text: "navActivity", icon: "activity", isForAdmins: true },
  { to: "/settings", text: "navSettings", icon: "settings", isOnPhone: true },
];

/** The pages in the sidebar that this person may open. */
export const pagesFor = (person: Account): PageLink[] =>
  pages.filter(({ isForAdmins }) => !isForAdmins || person.role === "admin");
