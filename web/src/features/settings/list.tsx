import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import {
  backupsStatus,
  disks,
  notificationChannels,
  people,
  remoteAccessStatus,
  systemSpecs,
  updates,
} from "../../server";
import { useChoice } from "../../settings";
import { useInside } from "../../shell/inside";
import { usePreferences } from "../../shell/look";
import { remoteText } from "../../shell/remote-pill";
import { Chip, SearchField } from "../../ui/controls";
import { Icon, IconCircle } from "../../ui/icons";
import { backupWords } from "../home/widgets";
import { newsOf } from "../selfupdate/news";
import { plain } from "../selfupdate/result";
import { languages } from "./languages";
import { type Group, groups, type Section, sectionsFor } from "./sections";

const themes = { system: "themeAuto", light: "themeLight", dark: "themeDark" } as const;

/** One line about each part of the settings: how it is now. */
function useStates(): (id: Section["id"]) => string {
  const intl = useIntl();
  const { person } = useInside();
  const enabled = person.role === "admin";
  const { preferences } = usePreferences();
  const language = useChoice("language");
  const { data: specs } = useQuery(systemSpecs);
  const { data: everybody } = useQuery({ ...people, enabled });
  const { data: hardware } = useQuery({ ...disks, enabled });
  const { data: backups } = useQuery({ ...backupsStatus, enabled });
  const { data: remote } = useQuery({ ...remoteAccessStatus, enabled });
  const { data: channels } = useQuery({ ...notificationChannels, enabled });
  const { data: versions } = useQuery({ ...updates, enabled });

  return (id) => {
    switch (id) {
      case "account":
        return intl.formatMessage({ id: "settingsAccountText" });
      case "people":
        return everybody
          ? intl.formatMessage({ id: "settingsPeopleText" }, { count: everybody.length })
          : "";
      case "appearance":
        return intl.formatMessage({ id: themes[preferences.theme] });
      case "language":
        return languages.get(language) ?? intl.formatMessage({ id: "languageAuto" });
      case "disks":
        return hardware
          ? intl.formatMessage({ id: "widgetStorageDrives" }, { count: hardware.disks.length })
          : "";
      case "backups":
        return backups ? intl.formatMessage({ id: backupWords[backups.state] }) : "";
      case "remote":
        return remote ? remoteText(intl, remote) : "";
      case "notifications":
        return channels
          ? intl.formatMessage(
              { id: "settingsChannelsCount" },
              { count: channels.filter((c) => c.enabled).length },
            )
          : "";
      case "updates":
        return versions
          ? (newsOf(intl, versions) ?? `${brand.name} ${plain(versions.installed)}`)
          : "";
      case "activity":
        return intl.formatMessage({ id: "activityLink" });
      default:
        return specs ? `${specs.cpu_model} · ${specs.os_name}` : "";
    }
  };
}

/** All parts of the settings in groups. */
export function SettingsList() {
  const intl = useIntl();
  const { person } = useInside();
  const stateOf = useStates();
  const [only, setOnly] = useState<Group>();
  const [search, setSearch] = useState("");

  const wanted = search.trim().toLocaleLowerCase(intl.locale);
  const rows = sectionsFor(person)
    .map((section) => ({
      ...section,
      name: intl.formatMessage({ id: section.title }),
      state: stateOf(section.id),
    }))
    .filter(({ group }) => !only || group === only)
    .filter(({ name, state }) =>
      `${name}\n${state}`.toLocaleLowerCase(intl.locale).includes(wanted),
    );
  const mine = groups.filter(({ id }) => sectionsFor(person).some(({ group }) => group === id));

  return (
    <div className="grid grid-cols-1 gap-5">
      <div className="flex flex-wrap items-center gap-3">
        <fieldset className="-mx-4 flex w-[calc(100%+2rem)] min-w-0 gap-2 overflow-x-auto px-4 py-1 [scrollbar-width:none] wide:mx-0 wide:w-auto wide:px-0">
          <legend className="sr-only">
            <FormattedMessage id="settingsGroups" />
          </legend>
          <Chip isOn={!only} onClick={() => setOnly(undefined)}>
            <FormattedMessage id="storeCategoryAll" />
          </Chip>
          {mine.map(({ id, title }) => (
            <Chip key={id} isOn={only === id} onClick={() => setOnly(id)}>
              <FormattedMessage id={title} />
            </Chip>
          ))}
        </fieldset>
        <SearchField
          label={intl.formatMessage({ id: "settingsSearch" })}
          value={search}
          onChange={setSearch}
        />
      </div>
      {groups.map(({ id, title }) => {
        const inGroup = rows.filter(({ group }) => group === id);
        return (
          inGroup.length > 0 && (
            <section key={id} className="grid grid-cols-1 gap-2.5">
              <h2>
                <FormattedMessage id={title} />
              </h2>
              <ul className="rows">
                {inGroup.map(({ id: section, icon, name, state }) => (
                  <li key={section} className="grid">
                    <Link
                      to="/settings/$section"
                      params={{ section }}
                      className="state flex items-center gap-4 rounded-[inherit] px-5 py-3"
                    >
                      <IconCircle name={icon} />
                      <span className="grid min-w-0 flex-1">
                        <span className="text-base font-medium">{name}</span>
                        <span className="truncate text-on-surface-variant">
                          {state || "\u00A0"}
                        </span>
                      </span>
                      <Icon name="forward" className="size-6 text-on-surface-variant" />
                    </Link>
                  </li>
                ))}
              </ul>
            </section>
          )
        );
      })}
      <output>
        {rows.length === 0 && (
          <span className="text-on-surface-variant">
            <FormattedMessage id="settingsSearchNothing" />
          </span>
        )}
      </output>
    </div>
  );
}
