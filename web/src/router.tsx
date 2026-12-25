import {
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent,
} from "@tanstack/react-router";

import { Home } from "./features/home/home";
import { Broken } from "./shell/broken";
import { Layout } from "./shell/layout";
import { NotHere } from "./shell/not-here";

const root = createRootRoute({ component: Layout, notFoundComponent: NotHere });

// Only the code of the open page is downloaded. The router fetches the next one
// when the pointer or finger reaches its link.
const routes = [
  createRoute({ getParentRoute: () => root, path: "/", component: Home }),
  createRoute({
    getParentRoute: () => root,
    path: "/people",
    component: lazyRouteComponent(() => import("./features/accounts/people"), "People"),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/storage",
    component: lazyRouteComponent(() => import("./features/storage/storage"), "Storage"),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/updates",
    component: lazyRouteComponent(() => import("./features/selfupdate/updates"), "UpdatesPage"),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/activity",
    component: lazyRouteComponent(() => import("./features/activity/activity"), "Activity"),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/alerts",
    component: lazyRouteComponent(() => import("./features/notifications/inbox"), "AlertsInbox"),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/alerts/channels",
    component: lazyRouteComponent(
      () => import("./features/notifications/channels"),
      "AlertChannels",
    ),
  }),
  createRoute({
    getParentRoute: () => root,
    path: "/account",
    component: lazyRouteComponent(() => import("./features/accounts/account"), "MyAccount"),
  }),
];

export const router = createRouter({
  routeTree: root.addChildren(routes),
  defaultPreload: "intent",
  defaultErrorComponent: Broken,
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
