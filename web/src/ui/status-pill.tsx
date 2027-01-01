import type { ReactNode } from "react";

const tones = {
  neutral: "bg-surface-container-highest text-on-surface",
  accent: "bg-primary-container text-on-primary-container",
  danger: "bg-warn text-on-warn",
};

/** A few words about the state of something. It can't be pressed. */
export const StatusPill = ({
  children,
  tone = "neutral",
}: {
  children: ReactNode;
  tone?: keyof typeof tones;
}) => (
  <span
    className={`inline-flex min-h-7 items-center rounded-full px-3 text-[0.8125rem] font-medium ${tones[tone]}`}
  >
    {children}
  </span>
);
