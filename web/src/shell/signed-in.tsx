import { useQuery } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { useEffect, useState } from "react";

import type { Account } from "../api";
import type { Live } from "../features/live/live";
import { newRouter } from "../router";
import { myPreferences, serverSettings } from "../server";
import { choose, resolveTheme } from "../settings";
import { Inside } from "./inside";

let before: string | undefined;
let router: ReturnType<typeof newRouter> | undefined;

/** Everything behind the door. Strangers don't download it. */
export default function SignedIn({ person, live }: { person: Account; live: Live }) {
  // One for the life of the page: whoever signs in again continues where they were.
  const [routes] = useState(() => (router ??= newRouter(live.queries)));
  const { data: srv } = useQuery(serverSettings);
  const { data: prefs } = useQuery(myPreferences);

  // The theme follows a person to every device.
  useEffect(() => {
    if (!srv && !prefs) return;
    choose("theme", resolveTheme(prefs?.theme, srv?.default_theme));
  }, [srv, prefs]);

  // The same person continues on the page that was open. Somebody else begins at home.
  useEffect(() => {
    if (before !== undefined && before !== person.id)
      void routes.navigate({ to: "/", replace: true });
    before = person.id;
  }, [routes, person.id]);

  return (
    <Inside value={{ person, live }}>
      <RouterProvider router={routes} />
    </Inside>
  );
}
