import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ComponentType, lazy, Suspense, useEffect, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../internal/brand/brand.json";
import { alerts } from "../server";
import { useProblemText } from "../texts/problems";
import { useInside } from "./inside";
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

/** The top of every page. On a phone, the navigation is at the bottom, near the thumb. */
export function Header() {
  const intl = useIntl();
  const { person } = useInside();
  const links = pagesFor(person).filter(({ isAside }) => !isAside);
  const say = useProblemText();
  const signOutError = useSignOutError();
  const [Find, setFind] = useState<Find>(); // while it is open

  useEffect(() => {
    const open = (event: KeyboardEvent) => {
      const { key, metaKey, ctrlKey, shiftKey, altKey } = event;
      if (key.toLowerCase() !== "k" || shiftKey || altKey || !(isMac ? metaKey : ctrlKey)) return;
      event.preventDefault();
      // One thing at a time: the dialog that is open may show something only once.
      if (!document.querySelector("[role=dialog]")) setFind(findNow);
    };
    addEventListener("keydown", open);
    return () => removeEventListener("keydown", open);
  }, []);

  // Soon after the page itself. Then the search opens at once, and also works
  // while the server is away.
  useEffect(() => {
    const soon = setTimeout(() => void loadFind().catch(() => {}), 1500);
    return () => clearTimeout(soon);
  }, []);

  const { data: inbox } = useQuery(alerts);
  const unread = inbox?.unread ?? 0;

  return (
    <header className="mx-auto flex max-w-6xl flex-wrap items-center gap-2 px-6 py-2">
      <p className="mr-auto text-xl font-bold">{brand.name}</p>
      <nav
        aria-label={intl.formatMessage({ id: "navLabel" })}
        className="fixed inset-x-0 bottom-0 z-1 flex flex-wrap border-t border-line bg-page px-1 pt-1.5 pb-[max(0.375rem,env(safe-area-inset-bottom))] text-ink wide:static wide:border-0 wide:bg-transparent wide:p-0 wide:text-on-wall"
      >
        {links.map(({ to, text }) => (
          <Link
            key={to}
            to={to}
            className="flex min-h-12 flex-1 items-center justify-center rounded-full px-1 text-center text-sm font-medium hover:underline aria-[current=page]:bg-card aria-[current=page]:text-act wide:min-h-11 wide:px-4 wide:text-base wide:whitespace-nowrap"
          >
            <FormattedMessage id={text} />
          </Link>
        ))}
      </nav>
      <Link
        to="/alerts"
        aria-label={
          unread > 0
            ? intl.formatMessage({ id: "alertsUnreadLabel" }, { count: unread })
            : undefined
        }
        className="flex min-h-11 items-center gap-2 rounded-full px-3 text-sm font-medium hover:underline aria-[current=page]:bg-card aria-[current=page]:text-act wide:px-4 wide:text-base"
      >
        <FormattedMessage id="navAlerts" />
        {unread > 0 && (
          <span
            aria-hidden="true"
            className="inline-flex min-w-6 items-center justify-center rounded-full bg-lamp px-2 py-0.5 text-xs font-bold text-wall"
          >
            {unread}
          </span>
        )}
      </Link>
      <button
        type="button"
        className="flex min-h-11 items-center gap-2.5 rounded-full border border-on-wall/60 px-4 font-medium hover:underline"
        onClick={() => setFind(findNow)}
        onPointerEnter={() => void loadFind().catch(() => {})}
      >
        <FormattedMessage id="find" />
        <kbd className="hidden font-sans text-sm wide:inline">{isMac ? "⌘ K" : "Ctrl K"}</kbd>
      </button>
      {Find && (
        <Suspense>
          <Find onClose={() => setFind(undefined)} />
        </Suspense>
      )}
      {signOutError && (
        <p role="alert" className="basis-full text-end font-medium">
          {say(signOutError)}
        </p>
      )}
    </header>
  );
}
