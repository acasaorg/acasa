import { Navigate, useParams } from "@tanstack/react-router";

import { useInside } from "../../shell/inside";
import { InSettings } from "../../shell/page";
import { MyAccount } from "../accounts/account";
import { People } from "../accounts/people";
import { Activity } from "../activity/activity";
import { AlertChannels } from "../notifications/channels";
import { UpdatesPage } from "../selfupdate/updates";
import { Storage } from "../storage/storage";
import { About, Appearance, Backups, Language } from "./parts";
import { RemoteAccess } from "./remote-access";
import { type Section, sectionOf, sectionsFor } from "./sections";

const parts: Record<Section["id"], () => React.ReactNode> = {
  account: MyAccount,
  people: People,
  appearance: Appearance,
  language: Language,
  disks: Storage,
  backups: Backups,
  remote: RemoteAccess,
  notifications: AlertChannels,
  updates: UpdatesPage,
  activity: Activity,
  about: About,
};

/** One part of the settings, at its own address. */
export function SettingsSection() {
  const { person } = useInside();
  const id = sectionOf(useParams({ strict: false }).section ?? "");
  if (!id || !sectionsFor(person).some((section) => section.id === id))
    return <Navigate to="/settings" replace />;
  const Part = parts[id];
  return (
    <InSettings value>
      <Part key={id} />
    </InSettings>
  );
}
