import { Outlet } from "@tanstack/react-router";

import { Messages } from "../ui/message";
import { PhoneBar, Sidebar } from "./sidebar";
import { TopBar } from "./top-bar";

/** What stays while the pages change. */
export const Layout = () => (
  <>
    <TopBar />
    <Sidebar />
    <div className="pt-16 wide:pt-18 wide:pl-66">
      <Outlet />
    </div>
    <PhoneBar />
    <Messages />
  </>
);
