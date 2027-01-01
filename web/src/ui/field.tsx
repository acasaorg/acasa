import { type ComponentProps, useEffect, useId, useRef, useState } from "react";
import { FormattedMessage } from "react-intl";

import type { TextId } from "../texts/texts";

type Props = Omit<ComponentProps<"input">, "id"> & {
  label: TextId;
  help?: TextId;
  problem?: string | undefined;
};

/** Every field, menu and box for text looks like this. */
export const fieldClass =
  "min-h-12 w-full rounded-field border border-outline bg-surface px-4 text-on-surface aria-invalid:border-problem aria-invalid:outline-problem";

/** A label, an input, and below it either a hint or what is wrong. */
export function Field({ label, help, problem, className = "", ...props }: Props) {
  const id = useId();
  return (
    <div className="grid gap-1.5">
      <label htmlFor={id} className="font-medium">
        <FormattedMessage id={label} />
      </label>
      <input
        id={id}
        required
        aria-invalid={problem !== undefined}
        aria-describedby={`${id}-below`}
        className={`${fieldClass} ${className}`}
        {...props}
      />
      <p
        id={`${id}-below`}
        className={`text-sm ${problem ? "text-problem" : "text-on-surface-variant"}`}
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
  const box = useRef<HTMLInputElement>(null);
  // Browsers may remember what was sent in a field that isn't for passwords.
  useEffect(() => {
    const form = box.current?.form;
    const hide = () => setVisible(false);
    form?.addEventListener("submit", hide);
    return () => form?.removeEventListener("submit", hide);
  }, []);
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
          ref={box}
          type="checkbox"
          className="size-5 accent-primary"
          checked={visible}
          onChange={(e) => setVisible(e.target.checked)}
        />
        <FormattedMessage id="passwordShow" />
      </label>
    </div>
  );
}
