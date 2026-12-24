import { defineConfig, devices } from "@playwright/test";

const { defaultBrowserType: _, ...phone } = devices["Pixel 7"];

// The browser of the computer, so that nothing has to be downloaded. For Firefox: moz-firefox
const channel = process.env["E2E_BROWSER"] ?? "chrome";

export default defineConfig({
  testDir: "e2e",
  outputDir: "../.dev/e2e",
  fullyParallel: true,
  forbidOnly: !!process.env["CI"],
  timeout: 30_000,
  reporter: process.env["CI"] ? [["github"], ["list"]] : "list",
  use: {
    channel,
    browserName: channel.startsWith("moz-") ? "firefox" : "chromium",
    screenshot: "only-on-failure",
  },
  projects: [
    {
      name: "laptop, English, light",
      use: { viewport: { width: 1280, height: 800 }, locale: "en-GB", colorScheme: "light" },
    },
    { name: "phone, Romanian, dark", use: { ...phone, locale: "ro-RO", colorScheme: "dark" } },
  ],
});
