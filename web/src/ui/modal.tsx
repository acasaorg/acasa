import {
  type CSSProperties,
  type MouseEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { focusTitle } from "./title";

type Props = {
  children: ReactNode;
  className: string;
  /** For one that has its place beside something. */
  style?: CSSProperties | undefined;
  onClose: () => void;
  label?: string;
  labelledBy?: string;
  describedBy?: string;
  /** Where the keyboard continues, if the button that opened it can be gone. */
  focusAfter?: (() => HTMLElement | null) | undefined;
  /** What it shows can't be seen again, so a click beside it doesn't close it. */
  isOnlyNow?: boolean;
};

const canFocus = (element: Element | null): element is HTMLElement =>
  element instanceof HTMLElement && element.isConnected && element !== document.body;

/** Is a dialog open? Then shortcuts belong to it. */
export const isModalOpen = () => document.querySelector("dialog[open]") !== null;

/**
 * The browser's own dialog, which keeps the keyboard inside, closes with Escape and is
 * above everything. It opens several times faster than one that a library draws.
 */
export function Modal({
  children,
  className,
  style,
  onClose,
  label,
  labelledBy,
  describedBy,
  focusAfter,
  isOnlyNow = false,
}: Props) {
  const box = useRef<HTMLDialogElement>(null);
  const after = useRef(focusAfter);
  const isDownBeside = useRef(false);

  useEffect(() => {
    after.current = focusAfter;
  }, [focusAfter]);

  const before = useRef<Element>(null);
  useLayoutEffect(() => {
    const dialog = box.current;
    if (!dialog || dialog.open) return;
    before.current = document.activeElement;
    dialog.showModal();
  }, []);
  useEffect(
    () => () => {
      const wanted = after.current?.() ?? before.current;
      (canFocus(wanted) ? wanted : focusTitle())?.focus({ preventScroll: true });
    },
    [],
  );

  const isBeside = (event: MouseEvent) => event.target === box.current;
  return (
    // The keyboard closes it with Escape, which the browser turns into `cancel`.
    // oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-noninteractive-element-interactions
    <dialog
      ref={box}
      style={style}
      aria-label={label}
      aria-labelledby={labelledBy}
      aria-describedby={describedBy}
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
      onMouseDown={(event) => {
        isDownBeside.current = isBeside(event);
      }}
      onClick={(event) => {
        // Marking text and letting go beside the dialog is no click beside it.
        if (!isOnlyNow && isDownBeside.current && isBeside(event)) onClose();
      }}
      className={`glass m-auto max-h-[calc(100dvh-2rem)] rounded-panel text-on-surface ${className}`}
    >
      {children}
    </dialog>
  );
}
