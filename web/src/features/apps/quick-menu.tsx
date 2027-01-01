import { useNavigate } from "@tanstack/react-router";
import {
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  useEffect,
  useRef,
  useState,
} from "react";
import { FormattedMessage } from "react-intl";

import { Menu, type MenuItem, type Place } from "../../ui/menu";
import { leaveFrom } from "./fly";
import { addressOf, stateText, useRunning } from "./open";

const LONG = 500;
const MOVED = 10;

/**
 * The menu of an app on its icon: with the right button, with the menu key or Shift+F10,
 * or when a finger stays on it. Put the handlers on the link, and the menu beside it.
 */
export function useQuickMenu(id: string, name: string) {
  const navigate = useNavigate();
  const { app } = useRunning(id);
  const [open, setOpen] = useState<{ place: Place; link: HTMLElement }>();
  const finger = useRef<{ timer: number; x: number; y: number }>(undefined);
  const isLong = useRef(false);

  const letGo = () => {
    clearTimeout(finger.current?.timer);
    finger.current = undefined;
  };
  useEffect(() => () => clearTimeout(finger.current?.timer), []);

  const show = (link: HTMLElement, x?: number, y?: number) => {
    const { left, right, top, bottom } = link.getBoundingClientRect();
    const place = x && y ? { left: x, right: x, top: y, bottom: y } : { left, right, top, bottom };
    setOpen({ place, link });
  };

  const handlers = {
    onContextMenu: (event: MouseEvent<HTMLElement>) => {
      event.preventDefault();
      // Android sends this for a long press too, and the timer was there before or not.
      const isFinger = finger.current !== undefined;
      letGo();
      if (isFinger) isLong.current = true;
      // The keyboard has no place, and some browsers send the corner of the link.
      if (event.button === 2) show(event.currentTarget, event.clientX, event.clientY);
      else show(event.currentTarget);
    },
    // Not every browser turns these keys into the event above.
    onKeyDown: (event: KeyboardEvent<HTMLElement>) => {
      if (event.key !== "ContextMenu" && !(event.key === "F10" && event.shiftKey)) return;
      event.preventDefault();
      show(event.currentTarget);
    },
    onPointerDown: (event: PointerEvent<HTMLElement>) => {
      isLong.current = false;
      if (event.pointerType !== "touch") return;
      const link = event.currentTarget;
      letGo();
      finger.current = {
        x: event.clientX,
        y: event.clientY,
        // iPhones have no event for a long press.
        timer: window.setTimeout(() => {
          finger.current = undefined;
          isLong.current = true;
          show(link);
        }, LONG),
      };
    },
    onPointerMove: (event: PointerEvent<HTMLElement>) => {
      const from = finger.current;
      if (from && Math.hypot(event.clientX - from.x, event.clientY - from.y) > MOVED) letGo();
    },
    onPointerUp: letGo,
    onPointerCancel: letGo,
    onClick: (event: MouseEvent<HTMLElement>) => {
      // The finger that opened the menu doesn't open the app too.
      if (isLong.current) {
        isLong.current = false;
        event.preventDefault();
        return;
      }
      leaveFrom(id, event.currentTarget);
    },
  };

  const items: MenuItem[] = [
    {
      id: "details",
      icon: "info",
      name: <FormattedMessage id="appDetails" />,
      onSelect: () => {
        if (open) leaveFrom(id, open.link);
        void navigate({ to: "/apps/$id", params: { id } });
      },
    },
  ];
  if (app && !stateText(app))
    items.unshift({
      id: "open",
      icon: "open",
      name: <FormattedMessage id="widgetAppsOpen" />,
      href: addressOf(app),
    });

  const close = () => {
    isLong.current = false;
    setOpen(undefined);
  };
  const menu = open && <Menu label={name} items={items} place={open.place} onClose={close} />;
  return { handlers, menu };
}
