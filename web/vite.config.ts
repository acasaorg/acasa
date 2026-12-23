import babel from "@rolldown/plugin-babel";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

import brand from "../internal/brand/brand.json" with { type: "json" };

export default defineConfig({
  plugins: [
    react(),
    babel({ presets: [reactCompilerPreset()] }),
    { name: "brand", transformIndexHtml: (html) => html.replaceAll("%BRAND%", brand.name) },
  ],
  build: { target: "baseline-widely-available" },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
});
