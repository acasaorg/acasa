import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import type { StoreAppDetail, StoreChangelogEntry } from "../../api";
import { Refused } from "../../server";
import type { TextId } from "../../texts/texts";
import { type Action, stateOf, useAct, workText } from "./act";
import { AppIcon } from "./icon";
import { Access } from "./access";
import { useLanding } from "./fly";
import { DeleteApp } from "./delete";
import { Offers } from "./offers";
import { AppActions, AppState, FactCard, useRunning, whyShut } from "./open";
import { storeApp, storeApps } from "./queries";
import { useInside } from "../../shell/inside";
import { pageClass } from "../../shell/page";
import { useProblemText } from "../../texts/problems";
import { Button, buttonClass } from "../../ui/button";
import { StatusPill } from "../../ui/controls";
import { Card } from "../../ui/card";
import { Cancel, Dialog } from "../../ui/dialog";
import { Problem } from "../../ui/form";
import { Icon } from "../../ui/icons";
import type { MenuItem } from "../../ui/menu";
import { isModalOpen } from "../../ui/modal";
import { Skeleton } from "../../ui/states";
import { focusTitle } from "../../ui/title";
import { categoryTextId, releaseUrl } from "./shared";

/** What every page of an app begins with. It shows what is known already. */
function Head({
  id,
  name,
  icon,
  text,
  badges,
  isInstalled,
  state,
  children,
}: {
  id: string;
  name: string;
  icon?: string | undefined;
  text?: string | undefined;
  badges?: ReactNode;
  isInstalled: boolean;
  state?: ReactNode;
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
          {state ?? (isInstalled && <AppState id={id} />)}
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

/** How the app is, for everybody. */
function StoreState({ app }: { app: StoreAppDetail }) {
  const work = workText(app.job);
  const running = useRunning(app.id);
  const shut = app.state === "running" ? whyShut(running) : undefined;
  const text =
    work ??
    (app.installed
      ? (shut ?? stateOf(app.state))
      : app.state === "removed"
        ? "appDataKept"
        : app.state === "unfinished"
          ? "appUnfinished"
          : app.state === "damaged"
            ? "appDamaged"
            : undefined);
  return (
    <output id="app-state" className="flex min-h-6 items-center gap-2 text-sm font-medium">
      {text && (
        <>
          <span
            aria-hidden="true"
            className={`size-2 rounded-full ${app.state === "running" && !work && !shut ? "bg-good" : "bg-outline"}`}
          />
          <FormattedMessage id={text} />
        </>
      )}
    </output>
  );
}

/** The one thing that an admin most likely wants now. */
function MainAction({
  app,
  isWorking,
  act,
}: {
  app: StoreAppDetail;
  isWorking: boolean;
  act: (action: Action) => void;
}) {
  // An app that runs has "Open" here. If nobody can open it, starting does what is missing.
  const running = useRunning(app.id);
  const [action, text]: [Action, TextId] | [] = app.installed
    ? (app.state === "running" && whyShut(running)) ||
      ["stopped", "update_stuck"].includes(app.state)
      ? ["start", "appStartButton"]
      : []
    : app.can_install
      ? ["install", "storeInstallButton"]
      : [];
  return (
    action && (
      <Button
        type="button"
        busy={isWorking}
        aria-describedby="app-state"
        className="[--grow:3]"
        onClick={() => act(action)}
      >
        <FormattedMessage id={text} />
      </Button>
    )
  );
}

/** Why an app that isn't here has no button. */
function WhyNot({ app }: { app: StoreAppDetail }) {
  const say = useProblemText();
  if (app.installed || app.can_install || app.state !== "not_installed") return null;
  return app.offers === "ready" ? (
    <output className="text-sm text-on-surface-variant">
      {say(new Refused("app_not_available"))}
    </output>
  ) : (
    <Offers offers={app.offers} />
  );
}

/** A newer version, what it brings, and the button for it. */
function Update({
  app,
  version,
  onUpdate,
}: {
  app: StoreAppDetail;
  version: string;
  onUpdate: () => void;
}) {
  const say = useProblemText();
  const { last_update: last } = app;
  return (
    <Card className="grid gap-4">
      <div className="flex flex-wrap items-center gap-3">
        <h2>
          <FormattedMessage id="appUpdateTitle" values={{ version }} />
        </h2>
        {app.breaking_update && (
          <StatusPill tone="danger">
            <FormattedMessage id="storeBreakingBadge" />
          </StatusPill>
        )}
      </div>
      {app.pending_changes.map(
        (entry) =>
          (entry.maintainer_note ?? entry.upstream_summary) && (
            <p key={entry.version} className="whitespace-pre-line">
              {entry.maintainer_note ?? entry.upstream_summary}
            </p>
          ),
      )}
      <p className="text-on-surface-variant">
        <FormattedMessage id="appUpdateText" />
      </p>
      {last && !last.worked && last.to === version && (
        <p className="text-on-surface-variant">
          <FormattedMessage
            id="appUpdateLast"
            values={{ reason: say(new Refused(last.reason ?? "")) }}
          />
        </p>
      )}
      <Button className="justify-self-start" onClick={onUpdate}>
        <FormattedMessage id="appUpdateButton" values={{ version }} />
      </Button>
    </Card>
  );
}

/** The page of an app: what it is, how it is, and what can be done with it. */
export function AppDetail() {
  const { id } = useParams({ strict: false });
  const appId = typeof id === "string" ? id : "";
  const { person } = useInside();
  const say = useProblemText();
  const [isRemoving, setRemoving] = useState(false);
  const [isDeleting, setDeleting] = useState(false);

  const isAdmin = person.role === "admin";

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
    select: ({ apps }) => apps.find((a) => a.id === appId),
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

  const { act, follow, isStarting, problem } = useAct(app);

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

  const { installed, job } = app;
  const isWorking = isStarting || job?.state === "running" || app.state === "updating";
  const more: MenuItem[] = [];
  if (isAdmin && installed && !["update_stuck", "restoring"].includes(app.state)) {
    if (app.state === "running")
      more.push({
        id: "stop",
        icon: "stop",
        name: <FormattedMessage id="appStopButton" />,
        onSelect: () => act("stop"),
      });
    more.push({
      id: "remove",
      icon: "delete",
      name: <FormattedMessage id="storeUninstallButton" />,
      isDangerous: true,
      onSelect: () => setRemoving(true),
    });
  }
  if (
    isAdmin &&
    [
      "removed",
      "unfinished",
      "damaged",
      "running",
      "stopped",
      "update_stuck",
      "restoring",
    ].includes(app.state)
  )
    more.push({
      id: "delete",
      icon: "delete",
      name: <FormattedMessage id="appDeleteItem" />,
      isDangerous: true,
      onSelect: () => setDeleting(true),
    });

  return (
    <main className={pageClass}>
      <Head
        {...head}
        isInstalled={Boolean(installed)}
        state={<StoreState app={app} />}
        badges={
          installed && (
            <StatusPill tone="accent">
              <FormattedMessage id="storeInstalledBadge" />
            </StatusPill>
          )
        }
      >
        <AppActions id={app.id} more={more} isBusy={isWorking} canOpen={app.state === "running"}>
          {isAdmin && <MainAction app={app} isWorking={isWorking} act={act} />}
        </AppActions>
        {isAdmin && !isWorking && problem && <Problem>{say(problem)}</Problem>}
        {isAdmin && !isWorking && !problem && <WhyNot app={app} />}
        {isAdmin && !isWorking && app.state === "update_stuck" && (
          <p className="text-on-surface-variant">
            <FormattedMessage id="appUpdateStuckText" />
          </p>
        )}
        {isAdmin && !isWorking && app.state === "restoring" && (
          <p className="text-on-surface-variant">
            <FormattedMessage id="appRestoringText" />
          </p>
        )}
      </Head>

      {app.update_version && !isWorking && (
        <Update app={app} version={app.update_version} onUpdate={() => act("update")} />
      )}

      {isRemoving && (
        <Dialog
          title={<FormattedMessage id="appRemoveTitle" values={{ name: app.name }} />}
          text={<FormattedMessage id="appRemoveText" />}
          onClose={() => setRemoving(false)}
          focusAfter={focusTitle}
        >
          <div className="flex flex-wrap justify-end gap-3">
            <Cancel />
            <Button
              look="danger"
              onClick={() => {
                setRemoving(false);
                act("remove");
              }}
            >
              <FormattedMessage id="storeUninstallButton" />
            </Button>
          </div>
        </Dialog>
      )}
      {isDeleting && <DeleteApp app={app} onBegun={follow} onClose={() => setDeleting(false)} />}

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
    </main>
  );
}
