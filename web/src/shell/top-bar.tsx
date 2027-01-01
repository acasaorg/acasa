import { useQuery } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { type ComponentType, lazy, Suspense, useEffect, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../internal/brand/brand.json";
import { alerts } from "../server";
import { isDark } from "../settings";
import { useProblemText } from "../texts/problems";
import { BrandMark } from "../ui/brand-mark";
import { IconButton } from "../ui/button";
import { Icon } from "../ui/icons";
import { isModalOpen } from "../ui/modal";
import { useInside } from "./inside";
import { usePreferences } from "./look";
import { pagesFor } from "./pages";
import { useSignOutError } from "./sign-out";

type Find = ComponentType<{ onClose: () => void }>;
let loaded: Find | undefined;
const loadFind = async () => {
  const code = await import("../features/find/find");
  loaded = code.default;
  return code;
};
const LazyFind = lazy(loadFind);

// React shows a lazy component about 300 ms late, also when its code is there
// already. Whoever types at once would lose letters.
const findNow = (): Find => loaded ?? LazyFind;

const isMac = /Mac|iPhone|iPad/.test(navigator.userAgent);

/** The name, the search and what belongs to the person, on every page. */
export function TopBar() {
  const [Find, setFind] = useState<Find>();
  const openFind = () => setFind(findNow);

  useEffect(() => {
    const open = (event: KeyboardEvent) => {
      const { key, metaKey, ctrlKey, shiftKey, altKey } = event;
      if (key.toLowerCase() !== "k" || shiftKey || altKey || !(isMac ? metaKey : ctrlKey)) return;
      event.preventDefault();
      if (!isModalOpen()) setFind(findNow);
    };
    addEventListener("keydown", open);
    return () => removeEventListener("keydown", open);
  }, []);
  useEverythingSoon();

  return (
    <>
      <header className="glass fixed inset-x-0 top-0 z-20 flex h-16 items-center gap-1 px-3 wide:h-18 wide:gap-2 wide:px-5">
        <Link
          to="/"
          aria-label={brand.name}
          className="flex shrink-0 items-center gap-2.5 rounded-full text-[1.375rem] font-semibold tracking-[-0.02em] wide:w-56"
        >
          <BrandMark className="size-10 p-[5px]" />
          <span className="hidden wide:inline">{brand.name}</span>
        </Link>
        <button
          type="button"
          onClick={openFind}
          onPointerEnter={() => void loadFind().catch(() => {})}
          className="state mx-1 flex h-11 min-w-0 flex-1 items-center gap-3 rounded-full bg-surface-container-high px-3.5 text-on-surface-variant wide:mx-auto wide:h-12 wide:max-w-170 wide:px-5"
        >
          <Icon name="search" />
          <FormattedMessage id="find" />
          <span aria-hidden="true" className="ml-auto hidden text-[0.8125rem] wide:inline">
            {isMac ? "⌘ K" : "Ctrl K"}
          </span>
        </button>
        <ThemeButton />
        <AlertsLink />
        <Me />
      </header>
      {Find && (
        <Suspense>
          <Find onClose={() => setFind(undefined)} />
        </Suspense>
      )}
      <SignOutProblem />
    </>
  );
}

/** Loads the code of the search and of the other pages while nothing else happens, so
 * that the first click on them is as fast as the second. */
function useEverythingSoon() {
  const router = useRouter();
  const { person } = useInside();
  useEffect(() => {
    const soon = setTimeout(() => {
      void loadFind().catch(() => {});
      for (const { to } of pagesFor(person)) void router.preloadRoute({ to }).catch(() => {});
    }, 1000);
    return () => clearTimeout(soon);
  }, [router, person]);
}

function ThemeButton() {
  const intl = useIntl();
  const { change } = usePreferences();
  return (
    <IconButton
      label={intl.formatMessage({ id: "themeSwitch" })}
      onClick={() => change({ theme: isDark() ? "light" : "dark" })}
      className="hidden wide:grid"
    >
      <Icon name="theme" />
    </IconButton>
  );
}

function AlertsLink() {
  const intl = useIntl();
  const { data } = useQuery(alerts);
  const unread = data?.unread ?? 0;
  return (
    <Link
      to="/alerts"
      aria-label={
        unread > 0
          ? intl.formatMessage({ id: "alertsUnreadLabel" }, { count: unread })
          : intl.formatMessage({ id: "navAlerts" })
      }
      className="state press grid size-11 shrink-0 place-items-center rounded-full text-on-surface-variant aria-[current=page]:bg-primary-container aria-[current=page]:text-on-primary-container"
    >
      <Icon name="alerts" />
      {unread > 0 && (
        <span
          aria-hidden="true"
          className="absolute top-1 right-0.5 min-w-4.5 rounded-full bg-primary px-1 text-center text-[0.6875rem] leading-4.5 font-semibold text-on-primary"
        >
          {unread > 99 ? "99+" : unread}
        </span>
      )}
    </Link>
  );
}

function Me() {
  const intl = useIntl();
  const { person } = useInside();
  return (
    <Link
      to="/settings/$section"
      params={{ section: "account" }}
      aria-label={intl.formatMessage({ id: "navAccount" })}
      className="grid size-11 shrink-0 place-items-center rounded-full"
    >
      <Avatar name={person.name} className="state size-10" />
    </Link>
  );
}

/** The first letter of a name in a circle. */
export const Avatar = ({ name, className }: { name: string; className: string }) => (
  <span
    aria-hidden="true"
    className={`grid shrink-0 place-items-center rounded-full bg-primary font-semibold text-on-primary ${className}`}
  >
    {String.fromCodePoint(name.trim().codePointAt(0) ?? 63).toUpperCase()}
  </span>
);

function SignOutProblem() {
  const say = useProblemText();
  const error = useSignOutError();
  return (
    error && (
      <p
        role="alert"
        className="fixed right-4 bottom-24 z-30 max-w-sm rounded-tile border border-outline-variant bg-surface-container px-5 py-3 font-medium text-problem wide:bottom-4"
      >
        {say(error)}
      </p>
    )
  );
}
