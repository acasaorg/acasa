import { type ReactNode, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { Button } from "./button";
import { Icon } from "./icons";

export { StatusPill } from "./status-pill";

/** One of a few choices, side by side. */
export function SegmentedControl<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  label: string;
  value: T;
  options: { value: T; label: ReactNode }[];
  onChange: (next: T) => void;
}) {
  return (
    <fieldset className="choices">
      <legend className="sr-only">{label}</legend>
      {options.map((option) => (
        <button
          key={option.value}
          type="button"
          aria-pressed={option.value === value}
          onClick={() => onChange(option.value)}
          className="state"
        >
          {option.label}
        </button>
      ))}
    </fieldset>
  );
}

/** Shows only a part of a list. */
export const Chip = ({
  isOn,
  onClick,
  children,
}: {
  isOn: boolean;
  onClick: () => void;
  children: ReactNode;
}) => (
  <button
    type="button"
    aria-pressed={isOn}
    onClick={onClick}
    className="state press min-h-10 shrink-0 rounded-field border border-outline-variant px-4.5 font-medium text-on-surface-variant aria-pressed:border-transparent aria-pressed:bg-primary-container aria-pressed:text-on-primary-container"
  >
    {children}
  </button>
);

/** Looks for something in a list on the same page. */
export const SearchField = ({
  label,
  value,
  onChange,
}: {
  label: string;
  value: string;
  onChange: (next: string) => void;
}) => (
  <label className="flex min-h-11 min-w-45 flex-1 items-center gap-2.5 rounded-full bg-surface-container-high px-4 text-on-surface-variant has-focus-visible:outline-3 has-focus-visible:outline-primary">
    <Icon name="search" />
    <input
      type="search"
      value={value}
      aria-label={label}
      placeholder={label}
      onChange={(event) => onChange(event.target.value)}
      className="w-full bg-transparent text-on-surface outline-0 placeholder:text-on-surface-variant"
    />
  </label>
);

/** An address, and a button that copies it. */
export function CopyChip({ value, label }: { value: string; label?: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      // Only possible over HTTPS. The text can still be selected.
    }
  };
  const word = copied ? "copiedAddress" : "copyAddress";

  return (
    <div className="flex items-center justify-between gap-3 rounded-field bg-surface-container-high py-2 pr-2 pl-4">
      <div className="min-w-0">
        {label && <p className="text-[0.8125rem] text-on-surface-variant">{label}</p>}
        <p className="truncate font-medium select-all">{value}</p>
      </div>
      <Button
        look="quiet"
        onClick={() => void copy()}
        aria-label={`${intl.formatMessage({ id: word })} ${value}`}
        className="shrink-0 px-4"
      >
        <Icon name={copied ? "check" : "copy"} className="size-5" />
        <FormattedMessage id={word} />
      </Button>
    </div>
  );
}
