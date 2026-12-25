import { type App, listApps } from "../../api";
import { ask } from "../../server";

/** Where the app opens that somebody wanted before signing in, or undefined. */
export function addressOf(page: URL, apps: App[]): string | undefined {
  const app = apps.find(({ id }) => id === page.searchParams.get("app"));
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
