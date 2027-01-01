import type { QueryClient } from "@tanstack/react-query";
import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  lazyRouteComponent,
  redirect,
} from "@tanstack/react-router";

import { activity } from "./features/activity/queries";
import { storeApp, storeApps } from "./features/apps/queries";
import { Home } from "./features/home/home";
import { sectionOf } from "./features/settings/sections";
import { disks, people } from "./server";
import { Broken } from "./shell/broken";
import { Layout } from "./shell/layout";
import { NotHere } from "./shell/not-here";

const root = createRootRouteWithContext<{ queries: QueryClient }>()({
  component: Layout,
  notFoundComponent: NotHere,
});
const getParentRoute = () => root;

/** A page that has become a part of the settings. */
const moved = (section: string) => () => {
  throw redirect({ to: "/settings/$section", params: { section }, replace: true });
};

const settings = createRoute({
  getParentRoute,
  path: "/settings",
  component: lazyRouteComponent(() => import("./features/settings/settings"), "SettingsPage"),
});

// Only the code of the open page is downloaded. The router fetches the next one, and
// starts to ask for its data, when the pointer or finger reaches its link. A loader
// never waits: the page shows what is there already.
const routes = [
  createRoute({ getParentRoute, path: "/", component: Home }),
  createRoute({
    getParentRoute,
    path: "/apps",
    loader: ({ context }) => void context.queries.prefetchQuery(storeApps),
    component: lazyRouteComponent(() => import("./features/apps/store"), "AppStore"),
  }),
  createRoute({
    getParentRoute,
    path: "/apps/$id",
    loader: ({ context, params }) => void context.queries.prefetchQuery(storeApp(params.id)),
    component: lazyRouteComponent(() => import("./features/apps/detail"), "AppDetail"),
  }),
  createRoute({
    getParentRoute,
    path: "/people",
    loader: ({ context }) => void context.queries.prefetchQuery(people),
    component: lazyRouteComponent(() => import("./features/accounts/people"), "People"),
  }),
  createRoute({
    getParentRoute,
    path: "/storage",
    loader: ({ context }) => void context.queries.prefetchQuery(disks),
    component: lazyRouteComponent(() => import("./features/storage/storage"), "Storage"),
  }),
  createRoute({
    getParentRoute,
    path: "/activity",
    loader: ({ context }) => void context.queries.prefetchInfiniteQuery(activity),
    component: lazyRouteComponent(() => import("./features/activity/activity"), "Activity"),
  }),
  createRoute({
    getParentRoute,
    path: "/alerts",
    component: lazyRouteComponent(() => import("./features/notifications/inbox"), "AlertsInbox"),
  }),
  settings.addChildren([
    createRoute({
      getParentRoute: () => settings,
      path: "/",
      validateSearch: (search: Record<string, unknown>): { section?: string } =>
        typeof search["section"] === "string" ? { section: search["section"] } : {},
      beforeLoad: ({ search }) => {
        const section = sectionOf(search.section ?? "");
        if (section) moved(section)();
      },
      component: lazyRouteComponent(() => import("./features/settings/list"), "SettingsList"),
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "/$section",
      component: lazyRouteComponent(() => import("./features/settings/section"), "SettingsSection"),
    }),
  ]),
  createRoute({ getParentRoute, path: "/account", beforeLoad: moved("account") }),
  createRoute({ getParentRoute, path: "/updates", beforeLoad: moved("updates") }),
  createRoute({ getParentRoute, path: "/alerts/channels", beforeLoad: moved("notifications") }),
];

export const newRouter = (queries: QueryClient) =>
  createRouter({
    routeTree: root.addChildren(routes),
    context: { queries },
    defaultPreload: "intent",
    defaultPreloadDelay: 0,
    defaultErrorComponent: Broken,
  });

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof newRouter>;
  }
}
