import type { Account } from "../../api";
import type { TextId } from "../../texts/texts";
import type { IconName } from "../../ui/icons";

export type Group = "account" | "storage" | "system" | "help";

export type Section = {
  /** Its address: /settings/<id> */
  id:
    | "account"
    | "people"
    | "appearance"
    | "language"
    | "disks"
    | "backups"
    | "remote"
    | "notifications"
    | "updates"
    | "activity"
    | "about";
  group: Group;
  title: TextId;
  icon: IconName;
  isForAdmins?: true;
};

export const groups: { id: Group; title: TextId }[] = [
  { id: "account", title: "settingsGroupAccount" },
  { id: "storage", title: "navStorage" },
  { id: "system", title: "settingsGroupSystem" },
  { id: "help", title: "settingsGroupHelp" },
];

const sections: Section[] = [
  { id: "account", group: "account", title: "settingsAccount", icon: "account" },
  { id: "people", group: "account", title: "navPeople", icon: "people", isForAdmins: true },
  { id: "appearance", group: "account", title: "settingsSectionAppearance", icon: "look" },
  { id: "language", group: "account", title: "languageLabel", icon: "language" },
  { id: "disks", group: "storage", title: "settingsDisks", icon: "storage", isForAdmins: true },
  {
    id: "backups",
    group: "storage",
    title: "homeWidgetBackups",
    icon: "backup",
    isForAdmins: true,
  },
  {
    id: "remote",
    group: "system",
    title: "settingsRemoteTitle",
    icon: "remote",
    isForAdmins: true,
  },
  {
    id: "notifications",
    group: "system",
    title: "settingsSectionNotifications",
    icon: "alerts",
    isForAdmins: true,
  },
  { id: "updates", group: "system", title: "navUpdates", icon: "updates", isForAdmins: true },
  { id: "activity", group: "help", title: "navActivity", icon: "activity", isForAdmins: true },
  { id: "about", group: "help", title: "settingsAboutTitle", icon: "info" },
];

export const sectionsFor = (person: Account): Section[] =>
  sections.filter(({ isForAdmins }) => !isForAdmins || person.role === "admin");

/** Where the sections of earlier versions are now: /settings?section=<name> */
const moved = new Map<string, Section["id"]>([
  ["general", "about"],
  ["users", "people"],
  ["storage", "disks"],
]);

export function sectionOf(name: string): Section["id"] | undefined {
  return moved.get(name) ?? sections.find(({ id }) => id === name)?.id;
}
