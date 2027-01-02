import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import type { App } from "../../api";
import { appsList } from "../../server";
import { Button, buttonClass } from "../../ui/button";
import { Icon } from "../../ui/icons";
import { Menu, type MenuItem, type Place } from "../../ui/menu";

/** Apps have their own port on the address that somebody already uses for the server. */
export const addressOf = ({ port }: App) => `${location.protocol}//${location.hostname}:${port}/`;

/** What a person should know about an app that can't be opened now. */
export const stateText = (app: App | undefined) => {
  if (!app) return "appNotRunning";
  if (app.state === "open") return undefined;
  return app.state === "no_port" ? "widgetAppsNoPort" : "widgetAppsClosed";
};

/** Why nobody can open an app that runs. A new answer may already say that they can. */
export const whyShut = ({ app, isFetching }: ReturnType<typeof useRunning>) => {
  if (app?.state === "no_port") return "appPortTaken";
  return app?.state === "open" || isFetching ? undefined : "appCantOpen";
};

/** The app as the gateway knows it. Nothing before the server has answered. */
export function useRunning(id: string) {
  const { data, isFetching } = useQuery(appsList);
  return { isKnown: data !== undefined, isFetching, app: data?.find((one) => one.id === id) };
}

/** Can it be opened? In words, and with a dot. */
export function AppState({ id }: { id: string }) {
  const { isKnown, app } = useRunning(id);
  const reason = stateText(app);
  return (
    <p id="app-state" className="flex min-h-6 items-center gap-2 text-sm font-medium">
      {isKnown && (
        <>
          <span
            aria-hidden="true"
            className={`size-2 rounded-full ${reason ? "bg-outline" : "bg-good"}`}
          />
          <FormattedMessage id={reason ?? "appReady"} />
        </>
      )}
    </p>
  );
}

/** What can be done with an app: open it, else what is in here, and the rest in a menu. */
export function AppActions({
  id,
  more,
  isBusy = false,
  canOpen = true,
  children,
}: {
  id: string;
  more: MenuItem[];
  isBusy?: boolean;
  canOpen?: boolean;
  children?: ReactNode;
}) {
  const intl = useIntl();
  const { app } = useRunning(id);
  const button = useRef<HTMLButtonElement>(null);
  const [place, setPlace] = useState<Place>();
  const wide = "[--grow:3]";
  const label = (
    <>
      <Icon name="open" className="size-5" />
      <FormattedMessage id="widgetAppsOpen" />
    </>
  );
  return (
    <>
      <div className="connected w-full empty:hidden wide:max-w-90">
        {canOpen && app && !stateText(app) ? (
          <a href={addressOf(app)} className={buttonClass("main", wide)}>
            {label}
          </a>
        ) : children !== undefined ? (
          children
        ) : (
          <Button type="button" busy aria-describedby="app-state" className={wide}>
            {label}
          </Button>
        )}
        {more.length > 0 && (
          <Button
            ref={button}
            look="quiet"
            className="[--grow:0.6]"
            busy={isBusy}
            aria-haspopup="menu"
            aria-label={intl.formatMessage({ id: "appMore" })}
            title={intl.formatMessage({ id: "appMore" })}
            onClick={() => !isBusy && setPlace(button.current?.getBoundingClientRect())}
          >
            <Icon name="more" />
          </Button>
        )}
      </div>
      {place && (
        <Menu
          label={intl.formatMessage({ id: "appMore" })}
          items={more}
          place={place}
          onClose={() => setPlace(undefined)}
        />
      )}
    </>
  );
}

/** One fact about an app on a small card. */
export const FactCard = ({ name, children }: { name: ReactNode; children: ReactNode }) => (
  <div className="grid content-start gap-0.5 rounded-tile bg-surface-container px-4.5 py-3.5">
    <dt className="text-[0.8125rem] text-on-surface-variant">{name}</dt>
    <dd className="text-base font-semibold wrap-anywhere tabular-nums">{children}</dd>
  </div>
);
