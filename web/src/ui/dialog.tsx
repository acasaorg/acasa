import { Dialog as Base } from "@base-ui/react/dialog";
import type { ReactNode } from "react";
import { FormattedMessage } from "react-intl";

type Props = {
  title: ReactNode;
  text?: ReactNode;
  children: ReactNode;
  onClose: () => void;
};

/** A question or a small form on top of the page. */
export function Dialog({ title, text, children, onClose }: Props) {
  return (
    <Base.Root open onOpenChange={(open) => !open && onClose()}>
      <Base.Portal>
        <Base.Backdrop className="fixed inset-0 bg-shade" />
        <Base.Popup className="fixed inset-x-4 top-1/2 mx-auto grid max-h-[calc(100dvh-2rem)] max-w-md -translate-y-1/2 gap-5 overflow-y-auto rounded-panel bg-page p-6 text-ink">
          <Base.Title className="text-[1.375rem] font-semibold">{title}</Base.Title>
          {text && <Base.Description className="text-soft">{text}</Base.Description>}
          {children}
        </Base.Popup>
      </Base.Portal>
    </Base.Root>
  );
}

export function Cancel() {
  return (
    <Base.Close className="min-h-12 rounded-full bg-card px-6 font-semibold">
      <FormattedMessage id="cancel" />
    </Base.Close>
  );
}
