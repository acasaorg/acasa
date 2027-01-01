import { type ReactNode, useId } from "react";
import { useIntl } from "react-intl";

import { IconButton } from "./button";
import { Icon } from "./icons";
import { Modal } from "./modal";

type Props = {
  title: ReactNode;
  description?: ReactNode;
  children: ReactNode;
  onClose: () => void;
};

/** A dialog at the side, so that the page stays visible while it changes. */
export function Sheet({ title, description, children, onClose }: Props) {
  const intl = useIntl();
  const id = useId();
  return (
    <Modal
      labelledBy={id}
      describedBy={description ? `${id}-text` : undefined}
      onClose={onClose}
      className="mr-3 h-[calc(100dvh-1.5rem)] max-h-none w-[min(27rem,calc(100vw-1.5rem))] overflow-hidden"
    >
      <div className="flex h-full flex-col">
        <div className="flex items-start justify-between gap-3 py-5 pr-4 pl-6">
          <div className="grid gap-1">
            <h2 id={id}>{title}</h2>
            {description && (
              <p id={`${id}-text`} className="text-sm text-on-surface-variant">
                {description}
              </p>
            )}
          </div>
          <IconButton label={intl.formatMessage({ id: "closeLabel" })} onClick={onClose}>
            <Icon name="close" />
          </IconButton>
        </div>
        <div className="grid flex-1 content-start gap-6 overflow-y-auto px-6 pt-1 pb-6">
          {children}
        </div>
      </div>
    </Modal>
  );
}
