import type { ComponentProps } from "react";

const looks = {
  main: "min-h-12 bg-act px-6 font-semibold text-on-act",
  danger: "min-h-12 bg-warn px-6 font-semibold text-on-wall",
  quiet: "min-h-11 bg-card px-4 font-medium text-ink",
};

type Props = ComponentProps<"button"> & { busy?: boolean; look?: keyof typeof looks };

/** A page has one main button at most. While busy, it keeps its place and the focus. */
export function Button({ busy = false, look = "main", ...props }: Props) {
  return (
    <button
      type={look === "main" ? "submit" : "button"}
      aria-disabled={busy}
      className={`rounded-full transition-[scale,opacity] duration-100 active:scale-97 aria-disabled:opacity-60 ${looks[look]}`}
      {...props}
    />
  );
}
