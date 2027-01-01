import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useId } from "react";
import { FormattedMessage } from "react-intl";

import { installStoreApp, type StoreAppSummary } from "../../api";
import { appsList, ask } from "../../server";
import { useProblemText } from "../../texts/problems";
import { Button, buttonClass } from "../../ui/button";
import { StatusPill } from "../../ui/controls";
import { Problem } from "../../ui/form";
import { tell } from "../../ui/message";
import { Shape } from "../../ui/shape";
import { Wave } from "../../ui/wave";
import { leaveFrom } from "./fly";
import { AppIcon } from "./icon";
import { addressOf, stateText, useRunning } from "./open";
import { storeApps } from "./queries";
import { categoryTextId, modeTextId } from "./shared";

const tints = ["bg-tint-rose", "bg-tint-sand", "bg-tint-leaf", "bg-tint-sky", "bg-tint-plum"];

/** The same app always has the same colour and shape. */
const numberOf = (id: string) =>
  Array.from(id).reduce((sum, letter) => sum + (letter.codePointAt(0) ?? 0), 0);

/** An app in the store. The card leads to its page, and the button acts at once. */
export function StoreCard({ app, isAdmin }: { app: StoreAppSummary; isAdmin: boolean }) {
  const title = useId();
  const say = useProblemText();
  const queries = useQueryClient();
  const number = numberOf(app.id);

  const install = useMutation({
    mutationFn: () => ask(installStoreApp({ path: { id: app.id }, body: {} })),
    onSuccess: async () => {
      await Promise.all([
        queries.invalidateQueries({ queryKey: storeApps.queryKey }),
        queries.invalidateQueries({ queryKey: appsList.queryKey }),
      ]);
      tell("appInstalled", { name: app.name });
    },
  });

  return (
    <li className="store-card relative grid grid-rows-[auto_1fr] rounded-card bg-surface-container">
      <div
        className={`relative grid h-36 place-items-center overflow-hidden rounded-t-card ${tints[number % tints.length]}`}
      >
        <Shape kind={number} className="absolute size-36 text-surface/45" />
        <AppIcon iconSvg={app.icon_svg} name={app.name} className="relative size-18 text-xl" />
        <div className="absolute top-3 right-3 flex flex-wrap justify-end gap-1.5">
          {app.installed && app.installed_mode && app.installed_mode !== "curated" && (
            <StatusPill>
              <FormattedMessage id={modeTextId(app.installed_mode)} />
            </StatusPill>
          )}
          {app.update_available && (
            <StatusPill tone={app.breaking_update ? "danger" : "accent"}>
              <FormattedMessage id="storeUpdateBadge" />
            </StatusPill>
          )}
        </div>
      </div>

      <div className="flex flex-col gap-4 p-5">
        <div className="grid gap-1">
          <h2 id={title} className="wrap-anywhere">
            <Link
              to="/apps/$id"
              params={{ id: app.id }}
              onClick={(event) => {
                const card = event.currentTarget.closest("li");
                if (card) leaveFrom(app.id, card);
              }}
              className="cover outline-0"
            >
              {app.name}
            </Link>
          </h2>
          <p className="text-sm text-on-surface-variant">
            <FormattedMessage id={categoryTextId(app.category)} />
            {" · "}
            <span className="tabular-nums">{app.installed_version || app.version}</span>
            {app.developer && ` · ${app.developer}`}
          </p>
          <p className="mt-1.5 line-clamp-2 text-on-surface-variant">{app.description}</p>
        </div>
        {install.error && <Problem>{say(install.error)}</Problem>}
        <div className="mt-auto flex min-h-11 items-center">
          {install.isPending ? (
            <div className="flex-1">
              <Wave>
                <FormattedMessage id="appInstalling" />
              </Wave>
            </div>
          ) : app.installed ? (
            <Installed id={app.id} describedBy={title} />
          ) : (
            isAdmin && (
              <Button
                look="tonal"
                aria-describedby={title}
                onClick={() => install.mutate()}
                className="z-10"
              >
                <FormattedMessage id="storeInstallButton" />
              </Button>
            )
          )}
        </div>
      </div>
    </li>
  );
}

function Installed({ id, describedBy }: { id: string; describedBy: string }) {
  const { isKnown, app } = useRunning(id);
  const reason = stateText(app);
  if (!isKnown) return null;
  if (app && !reason)
    return (
      <a
        href={addressOf(app)}
        aria-describedby={describedBy}
        className={buttonClass("main", "z-10")}
      >
        <FormattedMessage id="widgetAppsOpen" />
      </a>
    );
  return (
    <p className="text-sm font-medium text-on-surface-variant">
      <FormattedMessage id="storeInstalledBadge" />
      {reason && (
        <>
          {" · "}
          <FormattedMessage id={reason} />
        </>
      )}
    </p>
  );
}
