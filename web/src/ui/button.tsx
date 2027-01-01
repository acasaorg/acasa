import type { ComponentProps } from "react";

const looks = {
  main: "bg-primary text-on-primary",
  tonal: "bg-primary-container text-on-primary-container",
  quiet: "bg-surface-container-highest text-on-surface",
  outline: "border border-outline text-primary",
  danger: "bg-warn text-on-warn",
  /** In a short message, which has the colours the other way round. */
  onMessage: "text-primary-container",
};

type Look = keyof typeof looks;

/** For a link that looks like a button too. */
export const buttonClass = (look: Look, className = "") =>
  `state press inline-flex min-h-11 items-center justify-center gap-2 rounded-full px-5.5 font-medium aria-disabled:opacity-60 ${looks[look]} ${className}`;

type Props = ComponentProps<"button"> & { busy?: boolean; look?: Look };

/** A page has one main button at most. While busy, it keeps its place and the focus. */
export function Button({ busy = false, look = "main", className, ...props }: Props) {
  return (
    <button
      type={look === "main" ? "submit" : "button"}
      aria-disabled={busy}
      className={buttonClass(look, className)}
      {...props}
    />
  );
}

/** Only an icon. The label is for everybody who can't see it. */
export function IconButton({
  label,
  className = "",
  ...props
}: ComponentProps<"button"> & { label: string }) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      className={`state press grid size-11 shrink-0 place-items-center rounded-full text-on-surface-variant disabled:opacity-40 ${className}`}
      {...props}
    />
  );
}
