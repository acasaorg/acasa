import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import { FormattedMessage, useIntl } from "react-intl";

import { metrics } from "../server";
import { size } from "../texts/format";
import { MeterBar } from "../ui/gauges";
import { Icon } from "../ui/icons";
import { useInside } from "./inside";
import { pagesFor } from "./pages";
import { ServerStatus, UpdateNews } from "./server-status";

const exact = { exact: true };

/** The pages with their names, at the left of a wide screen. */
export function Sidebar() {
  const intl = useIntl();
  const { person } = useInside();
  const pages = pagesFor(person);
  const path = useLocation({ select: ({ pathname }) => pathname });
  const now = pages.findIndex(({ to }) => path === to || (to !== "/" && path.startsWith(`${to}/`)));
  return (
    <div className="fixed top-18 bottom-0 left-0 hidden w-66 flex-col pt-3 pr-3 pb-3 wide:flex">
      <nav
        aria-label={intl.formatMessage({ id: "navLabel" })}
        className="relative grid min-h-0 content-start gap-0.5 overflow-y-auto"
      >
        {/* It moves to the page that is open. Each link is as high as the marker. */}
        {now >= 0 && (
          <span
            aria-hidden="true"
            className="marker absolute inset-x-0 top-0 h-13 rounded-r-full bg-primary-container"
            style={{ translate: `0 calc(${now} * (100% + 0.125rem))` }}
          />
        )}
        {pages.map(({ to, text, icon }) => (
          <Link
            key={to}
            to={to}
            {...(to === "/" && { activeOptions: exact })}
            className="state relative flex h-13 items-center gap-4 rounded-r-full px-6 font-medium text-on-surface-variant outline-offset-[-3px] aria-[current=page]:text-on-primary-container"
          >
            <Icon name={icon} />
            <FormattedMessage id={text} />
          </Link>
        ))}
      </nav>
      <div className="mt-auto ml-4 grid shrink-0 gap-1 pt-4">
        {person.role === "admin" && <Space />}
        {person.role === "admin" && <UpdateNews />}
        <ServerStatus />
      </div>
    </div>
  );
}

/** How full the disk is, on every page. */
function Space() {
  const intl = useIntl();
  const { data: now } = useQuery(metrics);
  const { disk_used_bytes: used, disk_total_bytes: total } = now ?? {};
  if (used === undefined || !total) return null;
  return (
    <Link
      to="/storage"
      className="state hidden gap-2 rounded-tile bg-surface-container p-4 text-[0.8125rem] text-on-surface-variant tall:grid"
    >
      <FormattedMessage id="navStorage" />
      <span className="text-[0.9375rem] font-semibold text-on-surface">
        <FormattedMessage id="spaceFree" values={{ size: size(intl, total - used) }} />
      </span>
      <MeterBar percent={(used / total) * 100} />
      <FormattedMessage
        id="spaceUsed"
        values={{ used: size(intl, used), total: size(intl, total) }}
      />
    </Link>
  );
}

/** The same pages at the bottom of a phone, where the thumb is. */
export function PhoneBar() {
  const intl = useIntl();
  const { person } = useInside();
  return (
    <nav
      aria-label={intl.formatMessage({ id: "navLabel" })}
      className="glass fixed inset-x-0 bottom-0 z-20 flex px-1 pt-2.5 pb-[max(0.75rem,env(safe-area-inset-bottom))] wide:hidden"
    >
      {pagesFor(person)
        .filter(({ isOnPhone }) => isOnPhone)
        .map(({ to, text, icon }) => (
          <Link
            key={to}
            to={to}
            {...(to === "/" && { activeOptions: exact })}
            className="group grid flex-1 justify-items-center gap-1 text-xs font-medium text-on-surface-variant aria-[current=page]:text-on-surface"
          >
            <span className="grid h-8 w-14 place-items-center rounded-full group-active:bg-surface-container-highest group-aria-[current=page]:bg-primary-container group-aria-[current=page]:text-on-primary-container">
              <Icon name={icon} />
            </span>
            <FormattedMessage id={text} />
          </Link>
        ))}
    </nav>
  );
}
