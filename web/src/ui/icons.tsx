import type { SVGProps } from "react";

import { symbols } from "./symbols";

export type IconName = keyof typeof symbols;

/** One of the icons in design/icons.json. What it means is always written beside it. */
export function Icon({
  name,
  className = "size-6",
  ...props
}: { name: IconName } & SVGProps<SVGSVGElement>) {
  return (
    <svg
      viewBox="0 -960 960 960"
      fill="currentColor"
      aria-hidden="true"
      className={`shrink-0 ${className}`}
      {...props}
    >
      <path d={symbols[name]} />
    </svg>
  );
}

/** The circle in front of a row or a title. */
export const IconCircle = ({ name }: { name: IconName }) => (
  <span className="grid size-10 shrink-0 place-items-center rounded-full bg-primary-container text-on-primary-container">
    <Icon name={name} className="size-[22px]" />
  </span>
);
