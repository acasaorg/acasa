import { useEffect, useState } from "react";
import { FormattedMessage } from "react-intl";

import { LONGEST_UPDATE } from "../features/live/live";
import { BrandMark } from "../ui/brand-mark";
import { buttonClass } from "../ui/button";

const ASK_AGAIN = 1000;

/** In place of every page while acasa is replaced. The new version, or the old one
 * after a failure, has other files, so the whole page loads again. */
export function Updating() {
  const [isLong, setLong] = useState(false);

  useEffect(() => {
    if (isLong) return undefined;
    const start = Date.now();
    let timer: ReturnType<typeof setTimeout>;
    const ask = async () => {
      const isBack = await fetch("/api/v1/health", { cache: "no-store" }).then(
        ({ ok }) => ok,
        () => false,
      );
      if (isBack) location.reload();
      else if (Date.now() - start > LONGEST_UPDATE) setLong(true);
      else timer = setTimeout(() => void ask(), ASK_AGAIN);
    };
    timer = setTimeout(() => void ask(), ASK_AGAIN);
    return () => clearTimeout(timer);
  }, [isLong]);

  return (
    <main className="grid min-h-dvh place-items-center px-4 py-10" aria-live="polite">
      <div className="bg-surface-container grid max-w-md justify-items-center gap-4 rounded-panel p-8 text-center">
        <BrandMark className="size-12" />
        <h1>
          <FormattedMessage id={isLong ? "updatingLongTitle" : "updatingTitle"} />
        </h1>
        <p className="max-w-[40ch] text-on-surface-variant">
          <FormattedMessage id={isLong ? "updatingLongText" : "updatingText"} />
        </p>
        {isLong && (
          <button type="button" className={buttonClass("main")} onClick={() => location.reload()}>
            <FormattedMessage id="loadAgain" />
          </button>
        )}
      </div>
    </main>
  );
}
