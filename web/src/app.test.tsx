import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";

import { App } from "./app";

test("shows the product name", () => {
  expect(renderToStaticMarkup(<App />)).toContain("<h1>acasa</h1>");
});
