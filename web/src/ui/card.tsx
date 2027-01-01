import type { ReactNode } from "react";

import { Icon, type IconName } from "./icons";

/** The one surface for content that isn't a list. */
export function Card({ children, className = "" }: { children: ReactNode; className?: string }) {
  return <div className={`rounded-card bg-surface-container p-5 ${className}`}>{children}</div>;
}

/** A card with an icon and a title. */
export function TitledCard({
  title,
  icon,
  badge,
  children,
  className = "",
}: {
  title: ReactNode;
  icon: IconName;
  badge?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section
      className={`grid content-start gap-4 rounded-card bg-surface-container p-5 ${className}`}
    >
      <header className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <h2 className="flex min-w-0 items-center gap-2.5 text-sm font-medium text-on-surface-variant">
          <Icon name={icon} className="size-5" />
          {title}
        </h2>
        {badge}
      </header>
      {children}
    </section>
  );
}
