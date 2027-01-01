// What each browser remembers about the look, so that a page is right from its first moment.
// The server keeps the theme too, for every device of a person.
import { useSyncExternalStore } from "react";

export type ThemeChoice = "" | "light" | "dark";
export type ChoiceKey = "theme" | "language";

const listeners = new Set<() => void>();

/** What was chosen locally, or "" for "decide for me". */
export function choice(name: ChoiceKey): string {
  try {
    return localStorage.getItem(name) ?? "";
  } catch {
    return ""; // the browser forbids it
  }
}

/** Remembers a choice locally and notifies subscribed components. */
export function choose(name: ChoiceKey, value: string) {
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

export const useChoice = (name: ChoiceKey) => useSyncExternalStore(subscribe, () => choice(name));

export function applyTheme() {
  const theme = choice("theme");
  document.documentElement.style.colorScheme = theme === "light" || theme === "dark" ? theme : "";
}

/** Whether the page is dark now, also when the device decides. */
export const isDark = () =>
  choice("theme") === "dark" ||
  (choice("theme") !== "light" && matchMedia("(prefers-color-scheme: dark)").matches);

/** Converts API theme enum ("system" | "light" | "dark") to local choice value. */
export function resolveTheme(accountTheme?: string, serverDefault?: string): ThemeChoice {
  if (accountTheme === "light" || accountTheme === "dark") return accountTheme;
  if (serverDefault === "light" || serverDefault === "dark") return serverDefault;
  return "";
}

subscribe(applyTheme);
