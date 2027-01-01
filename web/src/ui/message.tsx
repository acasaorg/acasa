import { useEffect, useState, useSyncExternalStore } from "react";
import { FormattedMessage } from "react-intl";

import type { TextId } from "../texts/texts";
import { Button } from "./button";

type Message = {
  text: TextId;
  values?: Record<string, string> | undefined;
  /** Only for what can be taken back completely. Everything else asks before it happens. */
  undo?: (() => void) | undefined;
};

let now: Message | undefined;
const listeners = new Set<() => void>();
const show = (next: Message | undefined) => {
  now = next;
  for (const tell of listeners) tell();
};

const listen = (tell: () => void) => {
  listeners.add(tell);
  return () => listeners.delete(tell);
};

/** Says at the bottom of the page what just happened. A new message replaces the last. */
export const tell = (text: TextId, values?: Message["values"], undo?: Message["undo"]) =>
  show({ text, values, undo });

/** The place of the message. It is always there, so that screen readers hear a new one. */
export function Messages() {
  const message = useSyncExternalStore(listen, () => now);
  const [isHeld, setHeld] = useState(false);

  useEffect(() => {
    if (!message || isHeld) return undefined;
    const timer = setTimeout(() => show(undefined), message.undo ? 8000 : 4500);
    return () => clearTimeout(timer);
  }, [message, isHeld]);
  // It doesn't wait for the next person who signs in.
  useEffect(() => () => show(undefined), []);

  return (
    <output
      aria-live="polite"
      className="pointer-events-none fixed inset-x-4 bottom-[calc(5.5rem+env(safe-area-inset-bottom))] z-30 flex justify-center wide:bottom-6 wide:left-66"
    >
      {message && (
        // Somebody who is still reading it, or on their way to the button, keeps it.
        // oxlint-disable-next-line jsx-a11y/no-static-element-interactions
        <span
          key={`${message.text} ${Object.values(message.values ?? {}).join(" ")}`}
          onPointerEnter={() => setHeld(true)}
          onPointerLeave={() => setHeld(false)}
          onFocus={() => setHeld(true)}
          onBlur={() => setHeld(false)}
          className="enter pointer-events-auto flex min-h-12 max-w-full items-center gap-2 rounded-field bg-on-surface py-1 pr-2 pl-4.5 font-medium text-surface"
        >
          <span className="min-w-0 py-2 pr-2.5 wrap-anywhere">
            <FormattedMessage id={message.text} values={message.values} />
          </span>
          {message.undo && (
            <Button
              look="onMessage"
              onClick={() => {
                message.undo?.();
                setHeld(false);
                show(undefined);
              }}
            >
              <FormattedMessage id="undo" />
            </Button>
          )}
        </span>
      )}
    </output>
  );
}
