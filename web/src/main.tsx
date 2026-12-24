import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "./app";
import { Live } from "./features/live/live";
import { newQueries } from "./server";
import "./styles.css";
import { chooseLanguage, loadTexts } from "./texts/texts";

const root = document.getElementById("root");
if (!root) throw new Error("index.html has no #root");

const language = chooseLanguage(navigator.languages);
document.documentElement.lang = language;
const texts = await loadTexts(language);

createRoot(root).render(
  <StrictMode>
    <App language={language} texts={texts} live={new Live(newQueries())} />
  </StrictMode>,
);
