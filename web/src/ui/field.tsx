import { type ComponentProps, useId, useState } from "react";
import { FormattedMessage } from "react-intl";

import type { TextId } from "../texts/texts";

type Props = Omit<ComponentProps<"input">, "id"> & {
  label: TextId;
  help?: TextId;
  problem?: string | undefined;
};

const input =
  "min-h-12 w-full rounded-field border border-edge bg-card px-4 aria-invalid:border-problem aria-invalid:outline-problem";

/** A label, an input, and below it either a hint or what is wrong. */
export function Field({ label, help, problem, className = "", ...props }: Props) {
  const id = useId();
  return (
    <div className="grid gap-1.5">
      <label htmlFor={id} className="font-semibold">
        <FormattedMessage id={label} />
      </label>
      <input
        id={id}
        required
        aria-invalid={problem !== undefined}
        aria-describedby={`${id}-below`}
        className={`${input} ${className}`}
        {...props}
      />
      <p
        id={`${id}-below`}
        className={`text-sm ${problem ? "text-problem" : "text-soft"}`}
        role={problem ? "alert" : undefined}
      >
        {problem ?? (help && <FormattedMessage id={help} />)}
      </p>
    </div>
  );
}

/** A password that the person can look at before sending it. */
export function PasswordField(props: Props) {
  const [visible, setVisible] = useState(false);
  return (
    <div className="grid gap-2">
      <Field
        type={visible ? "text" : "password"}
        spellCheck={false}
        autoCapitalize="none"
        {...props}
      />
      <label className="flex min-h-11 items-center gap-3">
        <input
          type="checkbox"
          className="size-5 accent-act"
          checked={visible}
          onChange={(e) => setVisible(e.target.checked)}
        />
        <FormattedMessage id="passwordShow" />
      </label>
    </div>
  );
}
