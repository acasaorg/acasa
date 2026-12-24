import { StrictMode, Suspense } from "react";
import { createRoot } from "react-dom/client";

import { App } from "./app";
import { Live } from "./features/live/live";
import { newQueries } from "./server";
import { applyTheme } from "./settings";
import { Safe } from "./shell/broken";
import { Waiting } from "./shell/waiting";
import "./styles.css";

const root = document.getElementById("root");
if (!root) throw new Error("index.html has no #root");

applyTheme();
const live = new Live(newQueries());

createRoot(root).render(
  <StrictMode>
    <Safe>
      <Suspense fallback={<Waiting />}>
        <App live={live} />
      </Suspense>
    </Safe>
  </StrictMode>,
);
