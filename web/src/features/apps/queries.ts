import { queryOptions } from "@tanstack/react-query";

import { getStoreApp, listStoreApps, type StoreApps } from "../../api";
import { ask } from "../../server";

/** The server loads the signed list in the background, and doesn't tell when it is here. */
const again = (offers: string | undefined) => (offers === "loading" ? 2000 : false);

/** The apps of the store and everything that is installed. */
export const storeApps = queryOptions({
  queryKey: ["store-apps"],
  queryFn: () => ask(listStoreApps()),
  refetchInterval: ({ state }) => again(state.data?.offers),
  select: ({ apps }: StoreApps) => apps,
});

/** Everything about one app. */
export const storeApp = (id: string) =>
  queryOptions({
    queryKey: ["store-app", id],
    queryFn: () => ask(getStoreApp({ path: { id } })),
    refetchInterval: ({ state }) => again(state.data?.offers),
  });
