// What a person chose for this browser. It works without the server, so the
// sign-in page looks right too.
import { useSyncExternalStore } from "react";

const listeners = new Set<() => void>();

function read(name: string): string {
  try {
    return localStorage.getItem(name) ?? "";
  } catch {
    return ""; // the browser forbids it
  }
}

/** Remembers a choice. An empty value means "decide for me". */
export function choose(name: "theme" | "language", value: string) {
  try {
    if (value) localStorage.setItem(name, value);
    else localStorage.removeItem(name);
  } catch {
    return;
  }
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  addEventListener("storage", listener); // another tab
  return () => {
    listeners.delete(listener);
    removeEventListener("storage", listener);
  };
}

export const useChoice = (name: "theme" | "language") =>
  useSyncExternalStore(subscribe, () => read(name));

/** Colours are pairs of light and dark, and this picks a side. */
export function applyTheme() {
  const theme = read("theme");
  document.documentElement.style.colorScheme = theme === "light" || theme === "dark" ? theme : "";
}
subscribe(applyTheme);
