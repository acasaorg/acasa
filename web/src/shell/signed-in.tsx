import { RouterProvider } from "@tanstack/react-router";
import { useEffect } from "react";

import type { Account } from "../api";
import type { Live } from "../features/live/live";
import { router } from "../router";
import { Inside } from "./inside";

let before: string | undefined;

/** Everything behind the door. Strangers don't download it. */
export default function SignedIn({ person, live }: { person: Account; live: Live }) {
  // The same person continues on the page that was open. Somebody else begins at home.
  useEffect(() => {
    if (before !== undefined && before !== person.id)
      void router.navigate({ to: "/", replace: true });
    before = person.id;
  }, [person.id]);
  return (
    <Inside value={{ person, live }}>
      <RouterProvider router={router} />
    </Inside>
  );
}
