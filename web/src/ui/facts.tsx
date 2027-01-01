import type { ReactNode } from "react";

export type Fact = { name: ReactNode; value: ReactNode };

/** Names on the left and what they are on the right. */
export const Facts = ({ facts, className = "" }: { facts: Fact[]; className?: string }) => (
  <dl className={`divide-y divide-outline-variant ${className}`}>
    {facts.map(({ name, value }, n) => (
      // The names never change their places.
      // oxlint-disable-next-line react/no-array-index-key
      <div key={n} className="flex items-baseline justify-between gap-4 py-3 text-sm">
        <dt className="shrink-0 text-on-surface-variant">{name}</dt>
        <dd className="min-w-0 text-right font-medium wrap-anywhere">{value}</dd>
      </div>
    ))}
  </dl>
);
