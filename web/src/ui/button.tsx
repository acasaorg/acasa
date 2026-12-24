import type { ComponentProps } from "react";

/** The one main action of a page. */
export function Button({ busy = false, ...props }: ComponentProps<"button"> & { busy?: boolean }) {
  return (
    <button
      type="submit"
      aria-disabled={busy}
      className="min-h-12 rounded-full bg-act px-6 font-semibold text-on-act transition-[scale,opacity] duration-100 active:scale-97 aria-disabled:opacity-60"
      {...props}
    />
  );
}
