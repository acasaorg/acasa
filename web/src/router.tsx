import {
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent,
  Outlet,
} from "@tanstack/react-router";

import { Home } from "./features/home/home";
import { NotHere } from "./shell/not-here";

const root = createRootRoute({ component: Outlet, notFoundComponent: NotHere });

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
    path: "/account",
    component: lazyRouteComponent(() => import("./features/accounts/account"), "MyAccount"),
  }),
];

export const router = createRouter({
  routeTree: root.addChildren(routes),
  defaultPreload: "intent",
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
