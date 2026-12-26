import { useEffect, useState } from "react";
import { FormattedMessage } from "react-intl";

import { LONGEST_UPDATE } from "../features/live/live";
import { House } from "../ui/house";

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
    <main
      className="grid min-h-dvh content-center justify-items-center gap-4 bg-wall px-6 text-center text-on-wall"
      aria-live="polite"
    >
      <div className="w-full max-w-sm">
        <House look="dark" />
      </div>
      <h1>
        <FormattedMessage id={isLong ? "updatingLongTitle" : "updatingTitle"} />
      </h1>
      <p className="max-w-[44ch]">
        <FormattedMessage id={isLong ? "updatingLongText" : "updatingText"} />
      </p>
      {isLong && (
        <button
          type="button"
          className="min-h-12 rounded-full bg-card px-6 font-semibold text-ink"
          onClick={() => location.reload()}
        >
          <FormattedMessage id="loadAgain" />
        </button>
      )}
    </main>
  );
}
