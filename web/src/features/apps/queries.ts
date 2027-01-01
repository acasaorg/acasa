import { queryOptions } from "@tanstack/react-query";

import { getStoreApp, listStoreApps } from "../../api";
import { ask } from "../../server";

/** Community catalogue + installed apps summary list. */
export const storeApps = queryOptions({
  queryKey: ["store-apps"],
  queryFn: async () => (await ask(listStoreApps())).apps,
});

/** Full App Store detail, version changelog timeline, and admin config for one app. */
export const storeApp = (id: string) =>
  queryOptions({
    queryKey: ["store-app", id],
    queryFn: () => ask(getStoreApp({ path: { id } })),
  });
