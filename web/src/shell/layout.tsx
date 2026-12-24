import { Outlet } from "@tanstack/react-router";

import { Header } from "./header";

/** What stays when another page opens. The top has the colour of the page's wall. */
export const Layout = () => (
  <>
    <div className="bg-wall text-on-wall transition-colors duration-300 has-[+.bg-warn]:bg-warn">
      <Header />
    </div>
    <Outlet />
  </>
);
