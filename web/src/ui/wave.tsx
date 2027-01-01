import type { ReactNode } from "react";

/** Something is going on, and nobody knows for how long. The words say what. */
export const Wave = ({ children }: { children: ReactNode }) => (
  <output className="grid gap-1.5 text-sm font-medium">
    {children}
    <span aria-hidden="true" className="block h-2.5 overflow-hidden text-primary">
      <svg className="wave h-2.5 w-[calc(100%+1.5rem)]">
        <defs>
          <pattern id="wave" width="24" height="10" patternUnits="userSpaceOnUse">
            <path d="M-6 5q6-6 12 0t12 0t12 0" fill="none" stroke="currentColor" strokeWidth="3" />
          </pattern>
        </defs>
        <rect width="100%" height="10" fill="url(#wave)" />
      </svg>
    </span>
  </output>
);
