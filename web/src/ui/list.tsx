import type { ReactNode } from "react";

/** A list whose rows belong together. Every list of acasa looks like this. */
export const Rows = ({ children }: { children: ReactNode }) => (
  <ul className="rows w-full">{children}</ul>
);

/** One row: what it is, something about it, and what can be done with it. */
export function Row({
  title,
  titleId,
  lead,
  text,
  end,
  children,
}: {
  title: ReactNode;
  titleId?: string;
  lead?: ReactNode;
  text?: ReactNode;
  end?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <li className="grid grid-cols-1 content-center gap-3 px-5 py-3">
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-3">
        {lead}
        <div className="min-w-0 flex-1 basis-48">
          <p id={titleId} className="text-base font-medium wrap-anywhere">
            {title}
          </p>
          {text && <div className="text-on-surface-variant wrap-anywhere">{text}</div>}
        </div>
        {end && (
          <div className="flex max-w-full flex-wrap items-center gap-2 wrap-anywhere">{end}</div>
        )}
      </div>
      {children}
    </li>
  );
}

/** Shaped like the list that is on its way. */
export const RowsPlaceholder = ({ label, count = 3 }: { label: string; count?: number }) => (
  <output aria-label={label} className="rows w-full">
    {Array.from({ length: count }, (_, n) => (
      <span key={n} className="grid content-center gap-2 px-5 py-3">
        <span className="h-5 w-56 max-w-full rounded-row bg-surface-container-high" />
        <span className="h-4 w-72 max-w-full rounded-row bg-surface-container-high" />
      </span>
    ))}
  </output>
);
