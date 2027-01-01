import { type RefObject, useLayoutEffect } from "react";

import { comeFrom } from "../../ui/motion";

let left: { id: string; place: DOMRect; at: number } | undefined;

/** Call it when a link to an app is pressed, so that its icon can move to the page. */
export function leaveFrom(id: string, link: Element) {
  const icon = link.querySelector("[data-app-icon]");
  if (icon) left = { id, place: icon.getBoundingClientRect(), at: performance.now() };
}

/** The icon on the page of an app comes from the icon that was pressed. */
export function useLanding(id: string, icon: RefObject<HTMLElement | null>, isThere: boolean) {
  useLayoutEffect(() => {
    if (!isThere || !icon.current) return;
    // Much later, nobody remembers where it was.
    if (left?.id === id && performance.now() - left.at < 1000) {
      // Only the icon moves then, not also the page below it.
      for (const moving of icon.current.closest("main")?.getAnimations() ?? []) moving.cancel();
      comeFrom(icon.current, left.place);
    }
    left = undefined;
  }, [id, icon, isThere]);
}
