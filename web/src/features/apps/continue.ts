import { type App, listApps } from "../../api";
import { ask } from "../../server";

/**
 * Where the app opens that somebody wanted before signing in, or undefined.
 * Only a port that acasa holds counts. Browsers send the session to every port of
 * this address, so on any other it would reach another program.
 */
export function addressOf(page: URL, apps: App[]): string | undefined {
  const wanted = page.searchParams.get("app");
  const app = apps.find(({ id, state }) => id === wanted && ["open", "closed"].includes(state));
  return app && `${page.protocol}//${page.hostname}:${app.port}/`;
}

/** The gateway sends strangers here with ?app=. Once they are inside, they go on. */
export async function continueToApp() {
  const page = new URL(location.href);
  if (!page.searchParams.has("app")) return;
  // Without an answer, or without the right to the app, home is a good place.
  const apps = await ask(listApps()).catch(() => []);
  const address = addressOf(page, apps);
  if (address) location.replace(address);
}
