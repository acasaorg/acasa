import { Component, type ReactNode, useEffect, useState } from "react";
import { FormattedMessage, IntlProvider } from "react-intl";

import { newestTexts } from "../texts/texts";
import { House } from "../ui/house";
import { Waiting } from "./waiting";

const KEY = "acasa.reloaded";
const NOT_AGAIN = 60_000;

/** Loads the page again, but not over and over, and not while nobody would answer. */
async function reload(): Promise<boolean> {
  try {
    if (Date.now() - Number(sessionStorage.getItem(KEY)) < NOT_AGAIN) return false;
    const { ok } = await fetch("/", { cache: "no-store" });
    if (!ok) return false;
    sessionStorage.setItem(KEY, String(Date.now()));
  } catch {
    return false; // the server is away, or the browser saves nothing
  }
  location.reload();
  return true;
}

/** In place of a page that failed. After an update of acasa, an open page asks for
 * files that no longer exist, and loading it again is all that it needs. */
export function Broken() {
  const [isHopeless, setHopeless] = useState(false);
  useEffect(() => {
    void reload().then((isReloading) => {
      if (!isReloading) setHopeless(true);
    });
  }, []);
  if (!isHopeless) return <Waiting />;

  const { language, texts } = newestTexts();
  return (
    <IntlProvider locale={language} messages={texts}>
      <main className="grid min-h-dvh content-center justify-items-center gap-4 bg-wall px-6 text-center text-on-wall">
        <div className="w-full max-w-sm">
          <House look="dark" />
        </div>
        <h1>
          <FormattedMessage id="brokenTitle" />
        </h1>
        <p className="max-w-[44ch]">
          <FormattedMessage id="brokenText" />
        </p>
        <button
          type="button"
          className="min-h-12 rounded-full bg-card px-6 font-semibold text-ink"
          onClick={() => location.reload()}
        >
          <FormattedMessage id="loadAgain" />
        </button>
      </main>
    </IntlProvider>
  );
}

/** React has no function for this yet. */
export class Safe extends Component<{ children: ReactNode }, { isBroken: boolean }> {
  override state = { isBroken: false };
  static getDerivedStateFromError = () => ({ isBroken: true });
  override render = () => (this.state.isBroken ? <Broken /> : this.props.children);
}
