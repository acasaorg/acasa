import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { gzipSync } from "node:zlib";

import babel from "@rolldown/plugin-babel";
import tailwind from "@tailwindcss/vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";

import brand from "../internal/brand/brand.json" with { type: "json" };

/** Writes a .gz file beside each script and style, for embed.go. */
const compress: Plugin = {
  name: "compress",
  apply: "build",
  writeBundle({ dir }) {
    const folder = join(dir ?? "dist", "assets");
    for (const name of readdirSync(folder).filter((n) => /\.(js|css)$/.test(n))) {
      writeFileSync(
        join(folder, `${name}.gz`),
        gzipSync(readFileSync(join(folder, name)), { level: 9 }),
      );
    }
  },
};

export default defineConfig({
  plugins: [
    react(),
    tailwind(),
    babel({ presets: [reactCompilerPreset()] }),
    { name: "brand", transformIndexHtml: (html) => html.replaceAll("%BRAND%", brand.name) },
    compress,
  ],
  // Keep the terminal scrollback intact so Vite never wipes the setup code or backend logs in "make dev".
  clearScreen: false,
  build: {
    target: "baseline-widely-available",
    // The content policy allows no font from inside a stylesheet, however small.
    assetsInlineLimit: (file) => (file.endsWith(".woff2") ? false : undefined),
  },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
  test: { include: ["src/**/*.test.{ts,tsx}"] },
});
