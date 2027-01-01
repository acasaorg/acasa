import type { IntlShape } from "react-intl";

/** "23 days", or "7 hours" on the first day. */
export function uptime(intl: IntlShape, seconds: number): string {
  const days = Math.floor(seconds / 86_400);
  return days > 0
    ? intl.formatMessage({ id: "uptimeDays" }, { days })
    : intl.formatMessage({ id: "uptimeHours" }, { hours: Math.floor(seconds / 3600) });
}
