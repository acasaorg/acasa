// The order matters: most browsers also claim to be Chrome or Safari.
const browsers = [
  ["Edg", "Edge"],
  ["OPR", "Opera"],
  ["SamsungBrowser", "Samsung Internet"],
  ["Firefox", "Firefox"],
  ["FxiOS", "Firefox"],
  ["Chrome", "Chrome"],
  ["CriOS", "Chrome"],
  ["Safari", "Safari"],
] as const;

const systems = [
  ["iPhone", "iPhone"],
  ["iPad", "iPad"],
  ["Android", "Android"],
  ["CrOS", "ChromeOS"],
  ["Windows", "Windows"],
  ["Mac OS X", "macOS"],
  ["Linux", "Linux"],
] as const;

/** The browser and system behind a User-Agent header, if they are clear. */
export function deviceOf(client: string): { browser: string; system: string } | undefined {
  const browser = browsers.find(([sign]) => client.includes(`${sign}/`))?.[1];
  const system = systems.find(([sign]) => client.includes(sign))?.[1];
  return browser && system ? { browser, system } : undefined;
}
