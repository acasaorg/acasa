import { type KeyboardEvent, type ReactNode, useRef } from "react";

import { Icon, type IconName } from "./icons";
import { Modal } from "./modal";

export type MenuItem = {
  id: string;
  icon: IconName;
  name: ReactNode;
  isDangerous?: boolean;
  /** Leaves acasa for this address. */
  href?: string;
  onSelect?: () => void;
};

const WIDTH = 264;
const EDGE = 8;

/** Where it opens: below a button, or at the point that was pressed. */
export type Place = { left: number; right: number; top: number; bottom: number };

const placed = ({ left, right, top, bottom }: Place, rows: number) => {
  const height = rows * 48 + 16;
  const x = left + WIDTH + EDGE > innerWidth ? right - WIDTH : left;
  const y = bottom + height + EDGE > innerHeight ? top - height - 4 : bottom + 4;
  return {
    margin: 0,
    width: WIDTH,
    left: Math.max(EDGE, x),
    top: Math.max(EDGE, y),
  };
};

const row = (isDangerous?: boolean) =>
  `state flex min-h-12 items-center gap-4 rounded-full px-4 text-left font-medium outline-offset-[-3px] ${isDangerous ? "text-problem" : ""}`;

/** A few actions for one thing. On a phone, they come up from the bottom. */
export function Menu({
  label,
  items,
  place,
  onClose,
  focusAfter,
}: {
  label: string;
  items: MenuItem[];
  place: Place;
  onClose: () => void;
  focusAfter?: () => HTMLElement | null;
}) {
  const list = useRef<HTMLDivElement>(null);
  const isWide = matchMedia("(min-width: 47.5rem)").matches;

  const move = (event: KeyboardEvent) => {
    const all = [...(list.current?.querySelectorAll<HTMLElement>("[role=menuitem]") ?? [])];
    const now = all.findIndex((item) => item === document.activeElement);
    const next = { ArrowDown: now + 1, ArrowUp: now - 1, Home: 0, End: all.length - 1 }[event.key];
    if (next !== undefined) {
      event.preventDefault();
      all.at(next % all.length)?.focus();
    } else if (event.key === "Tab") {
      event.preventDefault();
      onClose();
    }
  };

  return (
    <Modal
      label={label}
      onClose={onClose}
      focusAfter={focusAfter}
      className={`menu ${isWide ? "backdrop:bg-transparent" : "sheet"}`}
      style={isWide ? placed(place, items.length) : undefined}
    >
      {/* The items have the focus, one after the other. */}
      {/* oxlint-disable-next-line jsx-a11y/interactive-supports-focus */}
      <div
        ref={list}
        role="menu"
        aria-label={label}
        onKeyDown={move}
        onContextMenu={(event) => event.preventDefault()}
        className="grid p-2"
      >
        {items.map(({ id, icon, name, isDangerous, href, onSelect }) =>
          href ? (
            <a key={id} role="menuitem" href={href} className={row()}>
              <Icon name={icon} className="size-5" />
              {name}
            </a>
          ) : (
            <button
              key={id}
              type="button"
              role="menuitem"
              className={row(isDangerous)}
              onClick={() => {
                onClose();
                onSelect?.();
              }}
            >
              <Icon name={icon} className="size-5" />
              {name}
            </button>
          ),
        )}
      </div>
    </Modal>
  );
}
