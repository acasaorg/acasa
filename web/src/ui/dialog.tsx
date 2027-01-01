import { createContext, type ReactNode, use, useId } from "react";
import { FormattedMessage } from "react-intl";

import { Button } from "./button";
import { Modal } from "./modal";

type Props = {
  title: ReactNode;
  text?: ReactNode;
  children: ReactNode;
  onClose: () => void;
  /** What it shows can't be seen again, so a click beside it doesn't close it. */
  isOnlyNow?: boolean;
  /** Where the keyboard continues, if the button that opened it can be gone. */
  focusAfter?: () => HTMLElement | null;
};

const Close = createContext(() => {});

/** A question or a form above the page. */
export function Dialog({ title, text, children, onClose, isOnlyNow = false, focusAfter }: Props) {
  const id = useId();
  return (
    <Close value={onClose}>
      <Modal
        labelledBy={id}
        describedBy={text ? `${id}-text` : undefined}
        onClose={onClose}
        isOnlyNow={isOnlyNow}
        focusAfter={focusAfter}
        className="w-[min(30rem,calc(100vw-2rem))]"
      >
        <div className="grid grid-cols-1 gap-5 p-6">
          <h2 id={id} className="text-[1.375rem] tracking-[-0.01em] wrap-anywhere">
            {title}
          </h2>
          {text && (
            <p id={`${id}-text`} className="text-on-surface-variant">
              {text}
            </p>
          )}
          {children}
        </div>
      </Modal>
    </Close>
  );
}

export function Cancel() {
  const close = use(Close);
  return (
    <Button look="outline" onClick={close}>
      <FormattedMessage id="cancel" />
    </Button>
  );
}
