import type { ReactNode } from "react";

import { Icon, type IconName } from "./icons";
import { Shape } from "./shape";

/** As big as what is on its way, so that nothing jumps. */
export const Skeleton = ({ className = "h-24" }: { className?: string }) => (
  <div aria-hidden="true" className={`rounded-tile bg-surface-container ${className}`} />
);

/** Nothing is here. One sentence says so, and a button leads on where that helps. */
export const EmptyState = ({
  icon,
  text,
  children,
}: {
  icon: IconName;
  text: ReactNode;
  children?: ReactNode;
}) => (
  <div className="grid justify-items-center gap-4 px-4 py-8 text-center">
    <span className="relative grid size-24 place-items-center text-on-primary-container">
      <Shape kind={0} className="absolute inset-0 size-full text-primary-container" />
      <Icon name={icon} className="relative size-9" />
    </span>
    <p className="max-w-[40ch] text-on-surface-variant">{text}</p>
    {children}
  </div>
);
