import { useState } from "react";
import { FormattedRelativeTime } from "react-intl";

/** "5 minutes ago", and it keeps counting. */
export function Ago({ since }: { since: string }) {
  const [seconds] = useState(() =>
    Math.min(0, Math.round((Date.parse(since) - Date.now()) / 1000)),
  );
  return (
    <FormattedRelativeTime
      value={seconds}
      unit="second"
      numeric="auto"
      updateIntervalInSeconds={5}
    />
  );
}
