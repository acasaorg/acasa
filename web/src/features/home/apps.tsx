import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FormattedMessage } from "react-intl";

import { appsList } from "../../server";
import type { TextId } from "../../texts/texts";
import { buttonClass } from "../../ui/button";
import { EmptyState } from "../../ui/states";
import { stateOf } from "../apps/act";
import { AppIcon } from "../apps/icon";
import { stateText } from "../apps/open";
import { useQuickMenu } from "../apps/quick-menu";
import { storeApps } from "../apps/queries";

const tile =
  "state press grid h-full select-none [-webkit-touch-callout:none] content-start justify-items-center gap-2 rounded-tile px-0.5 py-2.5 text-center text-[0.8125rem] font-medium wide:gap-2.5 wide:px-2 wide:pt-4.5 wide:pb-3.5 wide:text-[0.9375rem]";

const iconSize = "size-[54px] text-lg wide:size-15";

/** Every app that is installed, as icons. Each leads to its page in acasa. */
export function Apps({ isAdmin }: { isAdmin: boolean }) {
  const { data: running, isPending: isRunningPending, isFetching } = useQuery(appsList);
  const { data: store, isPending: isStorePending } = useQuery(storeApps);
  const installed = (store ?? []).filter((app) => app.installed);
  const others = (running ?? []).filter(({ id }) => !installed.some((app) => app.id === id));
  /** The answer about the store can be there before the one about the ways to the apps. */
  const reasonOf = (id: string) => {
    const known = running?.find((app) => app.id === id);
    return isFetching && known?.state !== "no_port" ? undefined : stateText(known);
  };
  const isWaiting = (isRunningPending || isStorePending) && installed.length + others.length === 0;
  const isEmpty = running && store && installed.length + others.length === 0;

  return (
    <section className="grid grid-cols-1 gap-3">
      <div className="flex min-h-11 items-center justify-between gap-4">
        <h2>
          <FormattedMessage id="appsTitle" />
        </h2>
        {isAdmin && !isEmpty && (
          <Link to="/apps" className={buttonClass("tonal")}>
            <FormattedMessage id="homeAppsAdd" />
          </Link>
        )}
      </div>
      {/* As high as one row of apps, so that what is below doesn't jump. */}
      {isWaiting && <div aria-hidden="true" className="h-28 wide:h-35" />}
      {isEmpty && (
        <EmptyState icon="apps" text={<FormattedMessage id="appsNone" />}>
          {isAdmin && (
            <Link to="/apps" className={buttonClass("tonal")}>
              <FormattedMessage id="storeShowAll" />
            </Link>
          )}
        </EmptyState>
      )}
      <ul className="grid grid-cols-4 gap-1 wide:grid-cols-[repeat(auto-fill,minmax(138px,1fr))] wide:gap-3">
        {installed.map((app) => (
          <Tile
            key={app.id}
            id={app.id}
            name={app.name}
            icon={app.icon_svg}
            reason={app.state !== "running" ? stateOf(app.state) : reasonOf(app.id)}
          />
        ))}
        {others.map((app) => (
          <Tile key={app.id} id={app.id} name={app.id} reason={stateText(app)} />
        ))}
      </ul>
    </section>
  );
}

function Tile({
  id,
  name,
  icon,
  reason,
}: {
  id: string;
  name: string;
  icon?: string | undefined;
  reason?: TextId | undefined;
}) {
  const { handlers, menu } = useQuickMenu(id, name);
  return (
    <li>
      <Link to="/apps/$id" params={{ id }} aria-haspopup="menu" {...handlers} className={tile}>
        <AppIcon
          iconSvg={icon}
          name={name}
          className={`${iconSize} ${reason ? "opacity-50" : ""}`}
        />
        <span className="max-w-full wrap-anywhere">{name}</span>
        {reason && (
          <span className="text-on-surface-variant">
            <FormattedMessage id={reason} />
          </span>
        )}
      </Link>
      {menu}
    </li>
  );
}
