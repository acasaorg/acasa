// The parts of the settings that aren't a page somewhere else too.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import { type AccountPreferences, type ServerSettings, updateServerSettings } from "../../api";
import { ask, backupsStatus, serverSettings, systemSpecs } from "../../server";
import { choose, resolveTheme, useChoice } from "../../settings";
import { useInside } from "../../shell/inside";
import { usePreferences } from "../../shell/look";
import { Page } from "../../shell/page";
import { RemoteStatus } from "../../shell/remote-pill";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { SegmentedControl, StatusPill } from "../../ui/controls";
import { Facts } from "../../ui/facts";
import { Problem } from "../../ui/form";
import { Row, Rows } from "../../ui/list";
import { backupWords, useSpecs } from "../home/widgets";
import { plain } from "../selfupdate/result";
import { languages } from "./languages";

const CustomizeSheet = lazy(() => import("../home/customize-sheet"));

type Theme = AccountPreferences["theme"];
const themes = [
  { value: "system", label: <FormattedMessage id="themeAuto" /> },
  { value: "light", label: <FormattedMessage id="themeLight" /> },
  { value: "dark", label: <FormattedMessage id="themeDark" /> },
] as const;

export function Appearance() {
  const intl = useIntl();
  const say = useProblemText();
  const { person } = useInside();
  const { preferences, change, error } = usePreferences();
  const [isCustomizing, setCustomizing] = useState(false);
  return (
    <Page title="settingsSectionAppearance">
      {error && <Problem>{say(error)}</Problem>}
      <Rows>
        <Row
          title={<FormattedMessage id="themeLabel" />}
          text={<FormattedMessage id="settingsThemeHelp" />}
          end={
            <SegmentedControl<Theme>
              label={intl.formatMessage({ id: "themeLabel" })}
              value={preferences.theme}
              onChange={(theme) => change({ theme })}
              options={[...themes]}
            />
          }
        />
        {person.role === "admin" && <DefaultTheme />}
        <Row
          title={<FormattedMessage id="homeCustomizeTitle" />}
          text={<FormattedMessage id="homeCustomizeIntro" />}
          end={
            <Button look="quiet" onClick={() => setCustomizing(true)}>
              <FormattedMessage id="homeCustomize" />
            </Button>
          }
        />
      </Rows>
      {isCustomizing && (
        <Suspense>
          <CustomizeSheet role={person.role} onClose={() => setCustomizing(false)} />
        </Suspense>
      )}
    </Page>
  );
}

/** For everybody who hasn't chosen. Shows at once, and goes back if the server refuses. */
function DefaultTheme() {
  const intl = useIntl();
  const say = useProblemText();
  const queries = useQueryClient();
  const { preferences } = usePreferences();
  const { data } = useQuery(serverSettings);
  const show = (next: ServerSettings) => {
    queries.setQueryData(serverSettings.queryKey, next);
    choose("theme", resolveTheme(preferences.theme, next.default_theme));
  };
  const save = useMutation({
    mutationFn: (theme: Theme) => ask(updateServerSettings({ body: { default_theme: theme } })),
    onMutate: (theme) => {
      if (data) show({ ...data, default_theme: theme });
      return data;
    },
    onError: (_, _theme, before) => before && show(before),
  });
  return (
    <Row
      title={<FormattedMessage id="settingsDefaultThemeLabel" />}
      text={<FormattedMessage id="settingsDefaultThemeHelp" />}
      end={
        <SegmentedControl<Theme>
          label={intl.formatMessage({ id: "settingsDefaultThemeLabel" })}
          value={data?.default_theme ?? "system"}
          onChange={(theme) => save.mutate(theme)}
          options={[...themes]}
        />
      }
    >
      {save.error && <Problem>{say(save.error)}</Problem>}
    </Row>
  );
}

export function Language() {
  const intl = useIntl();
  const language = useChoice("language");
  return (
    <Page title="languageLabel">
      <Rows>
        <Row
          title={<FormattedMessage id="languageLabel" />}
          text={<FormattedMessage id="settingsLanguageHelp" />}
          end={
            <SegmentedControl
              label={intl.formatMessage({ id: "languageLabel" })}
              value={language}
              onChange={(next) => choose("language", next)}
              options={[
                { value: "", label: <FormattedMessage id="languageAuto" /> },
                ...Array.from(languages, ([value, label]) => ({ value, label })),
              ]}
            />
          }
        />
      </Rows>
    </Page>
  );
}

export function Backups() {
  const say = useProblemText();
  const { data, error } = useQuery(backupsStatus);
  const isReady = data && data.state !== "not_configured";
  return (
    <Page title="homeWidgetBackups">
      {error && <Problem>{say(error)}</Problem>}
      {data && (
        <Rows>
          <Row
            title={
              isReady ? (
                <FormattedMessage
                  id="widgetBackupsSnapshots"
                  values={{ count: data.snapshot_count }}
                />
              ) : (
                <FormattedMessage id="homeWidgetBackups" />
              )
            }
            text={
              isReady ? (
                <>
                  {data.last_verified_at && (
                    <FormattedMessage
                      id="widgetBackupsLastVerified"
                      values={{ ago: <Ago since={data.last_verified_at} /> }}
                    />
                  )}{" "}
                  {data.state !== "healthy" && <FormattedMessage id="widgetBackupsProblemText" />}
                </>
              ) : (
                <FormattedMessage id="widgetBackupsNotConfiguredText" />
              )
            }
            end={
              <StatusPill
                tone={
                  data.state === "failed"
                    ? "danger"
                    : data.state === "healthy"
                      ? "accent"
                      : "neutral"
                }
              >
                <FormattedMessage id={backupWords[data.state]} />
              </StatusPill>
            }
          />
        </Rows>
      )}
    </Page>
  );
}

export function About() {
  const { data: specs } = useQuery(systemSpecs);
  const hardware = useSpecs();
  return (
    <Page title="settingsAboutTitle" action={<RemoteStatus />}>
      <Facts
        className="rounded-card bg-surface-container px-5 py-1"
        facts={[
          {
            name: <FormattedMessage id="settingsServerNameLabel" />,
            value: specs && (
              <>
                {specs.hostname}
                <span className="block font-normal text-on-surface-variant">
                  <FormattedMessage id="settingsNameHelp" />
                </span>
              </>
            ),
          },
          ...hardware,
          {
            name: <FormattedMessage id="settingsRunning" />,
            value: specs && `${brand.name} ${plain(specs.acasa_version)}`,
          },
        ]}
      />
    </Page>
  );
}
