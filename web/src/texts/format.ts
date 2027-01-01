import type { IntlShape } from "react-intl";

const UNITS = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte", "petabyte"] as const;

/** A size as people know it from the box of a disk: 1 TB is 1000 GB. */
export function size(intl: IntlShape, bytes: number): string {
  let i = 0;
  let value = bytes;
  while (value >= 999.5 && i < UNITS.length - 1) {
    value /= 1000;
    i++;
  }
  return intl.formatNumber(value, {
    style: "unit",
    unit: UNITS[i],
    unitDisplay: i === 0 ? "long" : "short",
    maximumFractionDigits: value < 10 ? 1 : 0,
  });
}

/** "30 seconds" or "2 minutes", rounded up, so that nobody tries too early. */
export function duration(intl: IntlShape, seconds: number): string {
  const [value, unit] = seconds < 60 ? [seconds, "second"] : [Math.ceil(seconds / 60), "minute"];
  return intl.formatNumber(value, { style: "unit", unit, unitDisplay: "long" });
}
