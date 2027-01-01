import type { ReactNode } from "react";

/** A row that turns something on or off at once. The whole row can be pressed. */
export function SwitchRow({
  isOn,
  onChange,
  children,
}: {
  isOn: boolean;
  onChange: (next: boolean) => void;
  children: ReactNode;
}) {
  return (
    <label className="state group flex min-h-[inherit] items-center justify-between gap-4 rounded-[inherit] px-5 py-3">
      <span className="min-w-0 text-base font-medium wrap-anywhere">{children}</span>
      <span className="switch">
        <input
          type="checkbox"
          role="switch"
          aria-checked={isOn}
          checked={isOn}
          onChange={(event) => onChange(event.target.checked)}
        />
        <span aria-hidden="true" />
      </span>
    </label>
  );
}
