import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import {
  type CapabilityReportBody,
  type ComposeFileBody,
  type InstalledAppConfig,
  inspectAppCompose,
  installStoreApp,
  rollbackApp,
  saveAppConfig,
  type StoreAppDetail,
  type StoreChangelogEntry,
  uninstallApp,
} from "../../api";
import { appsList, ask, Refused } from "../../server";
import { AppIcon } from "./icon";
import { Access } from "./access";
import { useLanding } from "./fly";
import { AppActions, AppState, FactCard, useRunning } from "./open";
import { storeApp, storeApps } from "./queries";
import { useInside } from "../../shell/inside";
import { pageClass } from "../../shell/page";
import { useProblemText } from "../../texts/problems";
import { Button, buttonClass } from "../../ui/button";
import { Chip, SegmentedControl, StatusPill } from "../../ui/controls";
import { Card } from "../../ui/card";
import { Cancel, Dialog } from "../../ui/dialog";
import { fieldClass } from "../../ui/field";
import { Problem } from "../../ui/form";
import { Icon } from "../../ui/icons";
import type { MenuItem } from "../../ui/menu";
import { tell } from "../../ui/message";
import { isModalOpen } from "../../ui/modal";
import { Skeleton } from "../../ui/states";
import { focusTitle } from "../../ui/title";
import {
  CapabilitySummary,
  categoryTextId,
  modeTextId,
  parseEnvEntries,
  releaseUrl,
  setEnvValue,
} from "./shared";

type TabId = "overview" | "env" | "compose";
type EnvView = "guided" | "raw";
type UpdatePolicy = "safe" | "security" | "manual";

/** What every page of an app begins with. It shows what is known already. */
function Head({
  id,
  name,
  icon,
  text,
  badges,
  isInstalled,
  children,
}: {
  id: string;
  name: string;
  icon?: string | undefined;
  text?: string | undefined;
  badges?: ReactNode;
  isInstalled: boolean;
  children?: ReactNode;
}) {
  const intl = useIntl();
  const picture = useRef<HTMLDivElement>(null);
  useLanding(id, picture, true);
  return (
    <header className="grid gap-5">
      <Link
        to="/apps"
        aria-label={intl.formatMessage({ id: "storeBackToStore" })}
        title={intl.formatMessage({ id: "storeBackToStore" })}
        className="state press -ml-2.5 grid size-11 place-items-center rounded-full text-on-surface-variant"
      >
        <Icon name="back" />
      </Link>
      <div className="flex items-center gap-4.5 wide:gap-6">
        <div ref={picture} className="relative z-10 shrink-0">
          <AppIcon
            iconSvg={icon}
            name={name}
            className="size-21 text-2xl wide:size-28 wide:text-3xl"
          />
        </div>
        <div className="grid min-w-0 gap-1">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
            <h1 tabIndex={-1} data-title className="outline-0">
              {name}
            </h1>
            {badges}
          </div>
          {text && <p className="text-on-surface-variant">{text}</p>}
          {isInstalled && <AppState id={id} />}
        </div>
      </div>
      {children}
    </header>
  );
}

function ChangelogTimeline({
  entries,
  sourceUrl,
}: {
  entries: StoreChangelogEntry[];
  sourceUrl?: string;
}) {
  const [expanded, setExpanded] = useState<string[]>(() =>
    entries[0] ? [entries[0].version] : [],
  );

  const toggle = (version: string) => {
    setExpanded((prev) =>
      prev.includes(version) ? prev.filter((v) => v !== version) : [...prev, version],
    );
  };

  if (entries.length === 0) {
    return (
      <p className="text-on-surface-variant">
        <FormattedMessage id="storeNoChangelog" />
      </p>
    );
  }

  return (
    <ol className="relative grid gap-5 pl-6 before:absolute before:top-2 before:bottom-2 before:left-[7px] before:w-px before:bg-outline-variant">
      {entries.map((entry, idx) => {
        const isOpen = expanded.includes(entry.version);
        const isLatest = idx === 0;
        const ghUrl = releaseUrl(sourceUrl, entry.github_release_tag);

        return (
          <li key={entry.version} className="relative grid gap-2.5">
            <span
              aria-hidden="true"
              className={`absolute top-3.5 -left-6 size-3.5 rounded-full ring-4 ring-surface-container ${
                isLatest ? "bg-primary" : "bg-outline"
              }`}
            />

            <div className="flex flex-wrap items-center justify-between gap-2">
              <button
                type="button"
                aria-expanded={isOpen}
                onClick={() => toggle(entry.version)}
                className="state -mx-3 inline-flex min-h-11 items-center gap-2 rounded-full px-3 text-left text-base font-medium"
              >
                <span>
                  <FormattedMessage id="storeReleaseVersion" values={{ version: entry.version }} />
                </span>
                <Icon name={isOpen ? "up" : "down"} className="size-5 text-on-surface-variant" />
              </button>

              <div className="flex flex-wrap items-center gap-1.5">
                {entry.breaking && (
                  <StatusPill tone="danger">
                    <FormattedMessage id="storeBreakingBadge" />
                  </StatusPill>
                )}
                {entry.security_fix && (
                  <StatusPill tone="accent">
                    <FormattedMessage id="storeSecurityBadge" />
                  </StatusPill>
                )}
                <time
                  dateTime={entry.date}
                  className="text-sm text-on-surface-variant tabular-nums"
                >
                  {entry.date}
                </time>
              </div>
            </div>

            {isOpen && (
              <div className="grid gap-2.5 text-sm leading-relaxed text-on-surface">
                {entry.maintainer_note && (
                  <div
                    className={`rounded-field border p-3.5 text-sm ${
                      entry.breaking
                        ? "border-problem/40 bg-surface-container-high text-on-surface"
                        : "bg-surface-container-high border-outline-variant text-on-surface"
                    }`}
                  >
                    <p className="whitespace-pre-line">{entry.maintainer_note}</p>
                  </div>
                )}

                {entry.upstream_summary && (
                  <p className="text-on-surface-variant">{entry.upstream_summary}</p>
                )}

                {ghUrl && (
                  <a
                    href={ghUrl}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex w-fit items-center gap-1 text-sm font-medium text-primary underline-offset-4 hover:underline"
                  >
                    <FormattedMessage id="storeViewGithubRelease" />
                  </a>
                )}
              </div>
            )}
          </li>
        );
      })}
    </ol>
  );
}

function EnvEditor({
  app,
  installed,
  onSaved,
}: {
  app: StoreAppDetail;
  installed: InstalledAppConfig;
  onSaved: () => Promise<void>;
}) {
  const intl = useIntl();
  const say = useProblemText();
  const rawId = useId();
  const [view, setView] = useState<EnvView>(app.env_defaults.length > 0 ? "guided" : "raw");
  const [envText, setEnvText] = useState(installed.env_text ?? "");
  const [policy, setPolicy] = useState<UpdatePolicy>(installed.auto_update);
  const rawRef = useRef<HTMLTextAreaElement>(null);

  const parsed = parseEnvEntries(envText);

  const saveMutation = useMutation({
    mutationFn: (payload: { env_text: string; auto_update: UpdatePolicy }) =>
      ask(
        saveAppConfig({
          path: { id: app.id },
          body: {
            env_text: payload.env_text,
            auto_update: payload.auto_update,
          },
        }),
      ),
    onSuccess: async () => {
      await onSaved();
    },
  });

  const handleGuidedChange = (key: string, value: string) => {
    setEnvText((prev) => setEnvValue(prev, key, value));
  };

  return (
    <Card className="grid gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="max-w-2xl text-sm text-on-surface-variant">
          <FormattedMessage id="storeEnvIntro" />
        </p>
        <SegmentedControl<EnvView>
          label={intl.formatMessage({ id: "storeTabEnv" })}
          value={view}
          onChange={setView}
          options={[
            { value: "guided", label: <FormattedMessage id="storeEnvGuided" /> },
            { value: "raw", label: <FormattedMessage id="storeEnvRaw" /> },
          ]}
        />
      </div>

      {view === "guided" && app.env_defaults.length > 0 ? (
        <div className="grid gap-3 wide:grid-cols-2">
          {app.env_defaults.map((item) => {
            const val = parsed.get(item.key) ?? item.default;
            const fieldId = `env-${item.key}`;
            return (
              <div
                key={item.key}
                className="bg-surface-container-high grid gap-1.5 rounded-tile p-3.5"
              >
                <label
                  htmlFor={fieldId}
                  className="font-mono text-sm font-semibold text-on-surface"
                >
                  {item.key}
                </label>
                <input
                  id={fieldId}
                  type="text"
                  value={val}
                  onChange={(event) => handleGuidedChange(item.key, event.target.value)}
                  spellCheck={false}
                  autoCapitalize="none"
                  className={`${fieldClass} font-mono`}
                />
                {item.description && (
                  <p className="text-sm text-on-surface-variant">{item.description}</p>
                )}
              </div>
            );
          })}
        </div>
      ) : (
        <div className="grid gap-1.5">
          <label htmlFor={rawId} className="text-sm font-semibold">
            <FormattedMessage id="storeEnvRaw" />
          </label>
          <textarea
            ref={rawRef}
            id={rawId}
            value={envText}
            onChange={(event) => setEnvText(event.target.value)}
            rows={10}
            spellCheck={false}
            placeholder="KEY=value"
            className={`${fieldClass} py-3 font-mono text-sm`}
          />
        </div>
      )}

      <div className="flex flex-wrap items-center justify-between gap-4 border-t border-outline-variant pt-4">
        <div className="grid gap-1.5">
          <p className="text-sm font-semibold text-on-surface-variant">
            <FormattedMessage id="storeAutoUpdateLabel" />
          </p>
          <SegmentedControl<UpdatePolicy>
            label={intl.formatMessage({ id: "storeAutoUpdateLabel" })}
            value={policy}
            onChange={setPolicy}
            options={[
              { value: "safe", label: <FormattedMessage id="storeAutoUpdateSafe" /> },
              { value: "security", label: <FormattedMessage id="storeAutoUpdateSecurity" /> },
              { value: "manual", label: <FormattedMessage id="storeAutoUpdateManual" /> },
            ]}
          />
        </div>

        <Button
          type="button"
          busy={saveMutation.isPending}
          onClick={() =>
            saveMutation.mutate({
              env_text: rawRef.current?.value ?? envText,
              auto_update: policy,
            })
          }
        >
          <FormattedMessage id="storeEnvSave" />
        </Button>
      </div>

      {saveMutation.error && <Problem>{say(saveMutation.error)}</Problem>}
    </Card>
  );
}

function ComposeEditor({
  app,
  installed,
  onSaved,
}: {
  app: StoreAppDetail;
  installed: InstalledAppConfig;
  onSaved: () => Promise<void>;
}) {
  const say = useProblemText();
  const editorId = useId();
  const initialFiles: ComposeFileBody[] =
    installed.compose_files.length > 0
      ? installed.compose_files
      : [{ name: "compose.yaml", content: app.compose_yaml ?? "services:\n" }];

  const [files, setFiles] = useState<ComposeFileBody[]>(initialFiles);
  const [activeFile, setActiveFile] = useState<string>(initialFiles[0]?.name ?? "compose.yaml");
  const [report, setReport] = useState<CapabilityReportBody | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const editorRef = useRef<HTMLTextAreaElement>(null);

  const currentFile: ComposeFileBody = files.find((f) => f.name === activeFile) ??
    files[0] ?? { name: "compose.yaml", content: "" };

  const snapshotFiles = (): ComposeFileBody[] => {
    const live = editorRef.current?.value;
    if (live === undefined) return files;
    return files.map((f) => (f.name === currentFile.name ? { ...f, content: live } : f));
  };

  const flushCurrent = () => {
    const live = editorRef.current?.value;
    if (live === undefined) return;
    setFiles((prev) =>
      prev.map((f) => (f.name === currentFile.name ? { ...f, content: live } : f)),
    );
  };

  const switchFile = (nextName: string) => {
    flushCurrent();
    setActiveFile(nextName);
  };

  const inspectMutation = useMutation({
    mutationFn: (payload: { compose_files: ComposeFileBody[]; env_text: string }) =>
      ask(inspectAppCompose({ path: { id: app.id }, body: payload })),
    onSuccess: (data) => setReport(data),
  });

  const saveMutation = useMutation({
    mutationFn: (payload: {
      compose_files: ComposeFileBody[];
      env_text: string;
      confirm_capabilities: boolean;
    }) =>
      ask(
        saveAppConfig({
          path: { id: app.id },
          body: {
            env_text: payload.env_text,
            compose_files: payload.compose_files,
            confirm_capabilities: payload.confirm_capabilities,
          },
        }),
      ),
    onSuccess: async (res) => {
      setReport(res.capabilities);
      await onSaved();
    },
  });

  const addOverrideFile = () => {
    const nextFiles = snapshotFiles();
    const hasDefault = nextFiles.some((f) => f.name === "compose.override.yaml");
    let nextName = "compose.override.yaml";
    if (hasDefault) {
      let n = 2;
      while (nextFiles.some((f) => f.name === `compose.extra-${n}.yaml`)) n++;
      nextName = `compose.extra-${n}.yaml`;
    }
    setFiles([...nextFiles, { name: nextName, content: "services:\n" }]);
    setActiveFile(nextName);
  };

  const removeFile = (name: string) => {
    if (name === "compose.yaml") return;
    const next = snapshotFiles().filter((f) => f.name !== name);
    setFiles(next);
    if (activeFile === name) setActiveFile("compose.yaml");
  };

  const needsConfirm =
    saveMutation.error instanceof Refused &&
    saveMutation.error.code === "capabilities_confirmation_required";
  const activeError = saveMutation.error ?? inspectMutation.error;

  return (
    <Card className="grid gap-4">
      <p className="text-sm text-on-surface-variant">
        <FormattedMessage id="storeComposeIntro" />
      </p>

      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap gap-1.5">
          {files.map((file) => {
            const active = file.name === currentFile.name;
            return (
              <Chip key={file.name} isOn={active} onClick={() => switchFile(file.name)}>
                {file.name}
              </Chip>
            );
          })}
        </div>

        <div className="flex flex-wrap gap-2">
          <Button look="quiet" onClick={addOverrideFile}>
            <FormattedMessage id="storeComposeAddOverride" />
          </Button>
          {currentFile.name !== "compose.yaml" && (
            <Button
              look="quiet"
              onClick={() => removeFile(currentFile.name)}
              className="text-problem"
            >
              <FormattedMessage id="storeComposeRemoveFile" />
            </Button>
          )}
        </div>
      </div>

      <label htmlFor={editorId} className="sr-only">
        {currentFile.name}
      </label>
      <textarea
        key={currentFile.name}
        ref={editorRef}
        id={editorId}
        defaultValue={currentFile.content}
        onBlur={flushCurrent}
        onChange={() => setConfirmed(false)}
        rows={14}
        spellCheck={false}
        className={`${fieldClass} py-3 font-mono text-sm`}
      />

      <CapabilitySummary
        report={report}
        confirmed={confirmed}
        onConfirmChange={setConfirmed}
        requireConfirm={needsConfirm}
      />

      {activeError && <Problem>{say(activeError)}</Problem>}

      <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
        <Button
          look="quiet"
          busy={inspectMutation.isPending}
          onClick={() =>
            inspectMutation.mutate({
              compose_files: snapshotFiles(),
              env_text: installed.env_text ?? "",
            })
          }
        >
          <FormattedMessage id="storeComposeInspect" />
        </Button>

        <Button
          type="button"
          busy={saveMutation.isPending}
          onClick={() =>
            saveMutation.mutate({
              compose_files: snapshotFiles(),
              env_text: installed.env_text ?? "",
              confirm_capabilities: confirmed,
            })
          }
        >
          <FormattedMessage id="storeEnvSave" />
        </Button>
      </div>
    </Card>
  );
}

/** App Store detail page with metadata strip, What's New timeline, .env, and Compose editors. */
export function AppDetail() {
  const { id } = useParams({ strict: false });
  const appId = typeof id === "string" ? id : "";
  const intl = useIntl();
  const navigate = useNavigate();
  const queries = useQueryClient();
  const { person } = useInside();
  const say = useProblemText();
  const [isRemoving, setRemoving] = useState(false);

  const isAdmin = person.role === "admin";
  const [tab, setTab] = useState<TabId>("overview");

  const {
    data: app,
    isPending,
    error,
  } = useQuery({
    ...storeApp(appId),
    enabled: Boolean(appId),
  });

  // The list of apps knows enough for the top of the page while the rest is on its way.
  const { data: listed } = useQuery({
    ...storeApps,
    select: (all) => all.find((a) => a.id === appId),
  });
  // And the store doesn't know every app that runs here.
  const running = useRunning(appId).app;
  const known = app ?? listed;
  const name = known?.name ?? running?.id;
  useEffect(() => {
    if (name) {
      document.title = `${name} · ${brand.name}`;
      if (!isModalOpen()) {
        focusTitle()?.focus({ preventScroll: true });
      }
    }
  }, [name]);

  const head = {
    id: appId,
    name: name ?? "",
    icon: known?.icon_svg,
    text: known?.description,
  };

  const refresh = async () => {
    await Promise.all([
      queries.invalidateQueries({ queryKey: storeApp(appId).queryKey }),
      queries.invalidateQueries({ queryKey: storeApps.queryKey }),
      queries.invalidateQueries({ queryKey: appsList.queryKey }),
    ]);
  };

  const handleConfigSaved = async () => {
    await refresh();
    tell("storeEnvSaved");
  };

  const installMutation = useMutation({
    mutationFn: () => ask(installStoreApp({ path: { id: appId }, body: {} })),
    onSuccess: async () => {
      await refresh();
      tell("appInstalled", { name: head.name });
    },
  });

  const uninstallMutation = useMutation({
    mutationFn: () => ask(uninstallApp({ path: { id: appId } })),
    onSuccess: async () => {
      setRemoving(false);
      await refresh();
      tell("appRemoved", { name: head.name });
      if (app?.source === "custom") {
        void navigate({ to: "/apps" });
      } else {
        setTab("overview");
      }
    },
  });

  const rollbackMutation = useMutation({
    mutationFn: () => ask(rollbackApp({ path: { id: appId } })),
    onSuccess: async () => {
      await refresh();
      tell("appRolledBack", { name: head.name });
    },
  });

  const resetCuratedMutation = useMutation({
    mutationFn: (envText: string) =>
      ask(
        saveAppConfig({
          path: { id: appId },
          body: { env_text: envText, reset_to_curated: true },
        }),
      ),
    onSuccess: handleConfigSaved,
  });

  const actionError = installMutation.error ?? rollbackMutation.error ?? resetCuratedMutation.error;

  if (isPending) {
    return (
      <main className={pageClass}>
        {name ? (
          <Head {...head} isInstalled={Boolean(listed?.installed ?? running)} />
        ) : (
          <Skeleton className="h-36" />
        )}
        <Skeleton className="h-64" />
      </main>
    );
  }

  if (error || !app) {
    return (
      <main className={pageClass}>
        {running ? (
          <Head {...head} isInstalled>
            <AppActions id={appId} more={[]} />
          </Head>
        ) : (
          <>
            <Link to="/apps" className={buttonClass("outline", "justify-self-start")}>
              <Icon name="back" className="size-5" />
              <FormattedMessage id="storeBackToStore" />
            </Link>
            <Problem>{say(error ?? new Refused("app_not_found"))}</Problem>
          </>
        )}
        {running && isAdmin && <Access id={appId} />}
      </main>
    );
  }

  const installed = app.installed;
  const activeTab: TabId = isAdmin && installed ? tab : "overview";
  const more: MenuItem[] = [];
  if (isAdmin && installed) {
    const {
      previous_version: previous,
      has_rollback: canGoBack,
      mode,
      env_text: values,
    } = installed;
    if (canGoBack && previous) {
      more.push({
        id: "rollback",
        icon: "activity",
        name: <FormattedMessage id="storeRollbackButton" values={{ version: previous }} />,
        onSelect: () => rollbackMutation.mutate(),
      });
    }
    if (app.source === "catalogue" && mode !== "curated") {
      more.push({
        id: "reset",
        icon: "backup",
        name: <FormattedMessage id="storeResetCuratedButton" />,
        onSelect: () => resetCuratedMutation.mutate(values ?? ""),
      });
    }
    more.push({
      id: "remove",
      icon: "delete",
      name: <FormattedMessage id="storeUninstallButton" />,
      isDangerous: true,
      onSelect: () => setRemoving(true),
    });
  }

  return (
    <main className={pageClass}>
      <Head
        {...head}
        isInstalled={Boolean(installed)}
        badges={
          installed && (
            <span className="flex flex-wrap gap-1.5">
              <StatusPill tone="accent">
                <FormattedMessage id="storeInstalledBadge" />
              </StatusPill>
              <StatusPill>
                <FormattedMessage id={modeTextId(installed.mode)} />
              </StatusPill>
            </span>
          )
        }
      >
        {installed ? (
          <AppActions
            id={app.id}
            more={more}
            isBusy={rollbackMutation.isPending || resetCuratedMutation.isPending}
          />
        ) : (
          isAdmin && (
            <div className="connected w-full wide:max-w-90">
              <Button
                type="button"
                busy={installMutation.isPending}
                onClick={() => !installMutation.isPending && installMutation.mutate()}
              >
                <FormattedMessage id="storeInstallButton" />
              </Button>
            </div>
          )
        )}
        {actionError && <Problem>{say(actionError)}</Problem>}
      </Head>

      {isRemoving && (
        <Dialog
          title={<FormattedMessage id="appRemoveTitle" values={{ name: app.name }} />}
          text={<FormattedMessage id="appRemoveText" />}
          onClose={() => setRemoving(false)}
          focusAfter={focusTitle}
        >
          {uninstallMutation.error && <Problem>{say(uninstallMutation.error)}</Problem>}
          <div className="flex flex-wrap justify-end gap-3">
            <Cancel />
            <Button
              look="danger"
              busy={uninstallMutation.isPending}
              onClick={() => !uninstallMutation.isPending && uninstallMutation.mutate()}
            >
              <FormattedMessage id="storeUninstallButton" />
            </Button>
          </div>
        </Dialog>
      )}

      <dl className="grid grid-cols-2 gap-2.5 wide:grid-cols-3 wide:gap-3 two:grid-cols-6">
        <FactCard name={<FormattedMessage id="storeMetaVersion" />}>
          {installed?.version ?? app.version}
        </FactCard>
        <FactCard name={<FormattedMessage id="storeMetaCategory" />}>
          <FormattedMessage id={categoryTextId(app.category)} />
        </FactCard>
        <FactCard name={<FormattedMessage id="storeMetaSource" />}>
          {app.source_url ? (
            <a
              href={app.source_url}
              target="_blank"
              rel="noreferrer"
              className="underline underline-offset-4"
            >
              <FormattedMessage id="storeMetaPublic" />
            </a>
          ) : (
            "—"
          )}
        </FactCard>
        <FactCard name={<FormattedMessage id="storeMetaDeveloper" />}>
          {app.developer || "—"}
        </FactCard>
        <FactCard name={<FormattedMessage id="storeMetaMaintainers" />}>
          {app.maintainers.length > 0 ? app.maintainers.join(", ") : "—"}
        </FactCard>
        <FactCard name={<FormattedMessage id="storeMetaCompatible" />}>
          {app.minimum_acasa_version ? `acasa ${app.minimum_acasa_version}+` : "acasa"}
        </FactCard>
      </dl>

      {isAdmin && running && <Access id={app.id} />}

      {/* Admin Tabs for Installed Apps */}
      {isAdmin && installed && (
        <div className="flex flex-wrap items-center justify-between gap-3">
          <SegmentedControl<TabId>
            label={intl.formatMessage({ id: "storeTabOverview" })}
            value={activeTab}
            onChange={(next) => {
              setTab(next);
            }}
            options={[
              { value: "overview", label: <FormattedMessage id="storeTabOverview" /> },
              { value: "env", label: <FormattedMessage id="storeTabEnv" /> },
              { value: "compose", label: <FormattedMessage id="storeTabCompose" /> },
            ]}
          />
        </div>
      )}

      {/* Tab Content */}
      {activeTab === "overview" && (
        <div className="grid gap-6 two:grid-cols-12">
          <div className="grid content-start gap-6 two:col-span-7">
            <Card className="grid gap-3">
              <h2>
                <FormattedMessage id="storeAboutTitle" values={{ name: app.name }} />
              </h2>
              <p className="text-sm leading-relaxed whitespace-pre-line text-on-surface-variant">
                {app.about || app.description}
              </p>
            </Card>

            {(app.data_folders.length > 0 ||
              app.ports.length > 0 ||
              Boolean(app.minimum_memory_mb) ||
              Boolean(app.gpu)) && (
              <Card className="grid gap-4">
                <h2>
                  <FormattedMessage id="storePermissionsTitle" />
                </h2>

                <dl className="grid gap-3 text-sm">
                  {app.data_folders.length > 0 && (
                    <div className="grid gap-1">
                      <dt className="text-sm font-medium text-on-surface-variant">
                        <FormattedMessage id="storeDataFoldersLabel" />
                      </dt>
                      <dd className="flex flex-wrap gap-1.5">
                        {app.data_folders.map((folder) => (
                          <code
                            key={folder}
                            className="bg-surface-container-high rounded-full px-2.5 py-0.5 font-mono text-sm text-on-surface"
                          >
                            {folder}
                          </code>
                        ))}
                      </dd>
                    </div>
                  )}

                  {app.ports.length > 0 && (
                    <div className="grid gap-1">
                      <dt className="text-sm font-medium text-on-surface-variant">
                        <FormattedMessage id="storeExtraPortsLabel" />
                      </dt>
                      <dd className="grid gap-1">
                        {app.ports.map((p) => (
                          <span key={`${p.service}:${p.port}:${p.protocol}`} className="text-sm">
                            <code className="font-mono font-semibold text-on-surface">
                              {p.port}/{p.protocol}
                            </code>
                            {" — "}
                            <span className="text-on-surface-variant">{p.purpose}</span>
                          </span>
                        ))}
                      </dd>
                    </div>
                  )}

                  {app.minimum_memory_mb ? (
                    <div className="grid gap-0.5">
                      <dt className="text-sm font-medium text-on-surface-variant">
                        <FormattedMessage id="storeMemoryLabel" />
                      </dt>
                      <dd className="font-medium text-on-surface tabular-nums">
                        {app.minimum_memory_mb} MB
                      </dd>
                    </div>
                  ) : null}

                  {app.gpu && (
                    <div className="grid gap-0.5">
                      <dt className="text-sm font-medium text-on-surface-variant">
                        <FormattedMessage id="storeGpuLabel" />
                      </dt>
                      <dd className="font-medium text-on-surface">{app.gpu}</dd>
                    </div>
                  )}
                </dl>
              </Card>
            )}
          </div>

          <div className="two:col-span-5">
            <Card className="grid gap-4">
              <h2>
                <FormattedMessage id="storeWhatsNewTitle" />
              </h2>
              <ChangelogTimeline entries={app.changelog} sourceUrl={app.source_url} />
            </Card>
          </div>
        </div>
      )}

      {activeTab === "env" && isAdmin && installed && (
        <EnvEditor
          key={`${app.id}:env:${installed.updated_at}`}
          app={app}
          installed={installed}
          onSaved={handleConfigSaved}
        />
      )}

      {activeTab === "compose" && isAdmin && installed && (
        <ComposeEditor
          key={`${app.id}:compose:${installed.updated_at}`}
          app={app}
          installed={installed}
          onSaved={handleConfigSaved}
        />
      )}
    </main>
  );
}
