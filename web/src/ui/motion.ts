/** What design/tokens.json says about a movement. */
const token = (name: string) =>
  getComputedStyle(document.documentElement).getPropertyValue(`--motion-${name}`);

/** The build writes 220ms as .22s. */
const time = (name: string) => {
  const value = token(name).trim();
  return Number.parseFloat(value) * (value.endsWith("ms") ? 1 : 1000);
};

const wantsStill = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

/**
 * Draws something from where it was before to where it is now. It is in its place at
 * once, also for clicks; only its picture comes later. Another movement replaces it.
 */
export function comeFrom(element: HTMLElement, before: DOMRect) {
  for (const old of element.getAnimations()) old.cancel();
  const now = element.getBoundingClientRect();
  if (wantsStill() || !now.width || !before.width) return;
  const x = before.left + before.width / 2 - (now.left + now.width / 2);
  const y = before.top + before.height / 2 - (now.top + now.height / 2);
  element.animate(
    [
      { transform: `translate(${x}px, ${y}px) scale(${before.width / now.width})` },
      { transform: "none" },
    ],
    { duration: time("page"), easing: token("ease").trim() },
  );
}
