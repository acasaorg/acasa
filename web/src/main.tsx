import { StrictMode, Suspense } from "react";
import { createRoot } from "react-dom/client";

import { App } from "./app";
import { Live } from "./features/live/live";
import { newQueries } from "./core-server";
import { applyTheme, choice } from "./settings";
import { Safe } from "./shell/broken";
import { Waiting } from "./shell/waiting";
import { chooseLanguage, loadTexts } from "./texts/texts";
import "./styles.css";

const root = document.getElementById("root");
if (!root) throw new Error("index.html has no #root");

applyTheme();
const live = new Live(newQueries());

const page = createRoot(root);
page.render(<Waiting />);

const show = () =>
  page.render(
    <StrictMode>
      <Safe>
        <Suspense fallback={<Waiting />}>
          <App live={live} />
        </Suspense>
      </Safe>
    </StrictMode>,
  );
// The texts first: after a fallback, React holds the page back for 300 ms.
// Without them, the page says itself what is wrong.
loadTexts(chooseLanguage([choice("language"), ...navigator.languages])).then(show, show);
