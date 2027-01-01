import { defineConfig, devices } from "@playwright/test";

// The browser of the computer, so that nothing has to be downloaded: Chrome, or the Firefox at this path.
const firefox = process.env["E2E_FIREFOX"];
const { defaultBrowserType: _, isMobile, ...phone } = devices["Pixel 7"];

export default defineConfig({
  testDir: "e2e",
  outputDir: "../.dev/e2e",
  fullyParallel: true,
  forbidOnly: true,
  // Each one starts a browser with up to 900 MB, and often several checks run at once.
  workers: 3,
  timeout: 30_000,
  reporter: "list",
  use: {
    ...(firefox
      ? {
          browserName: "firefox",
          channel: "moz-firefox",
          launchOptions: { executablePath: firefox },
        }
      : { browserName: "chromium", channel: "chrome" }),
    screenshot: "only-on-failure",
  },
  projects: [
    {
      name: "laptop, English, light",
      use: { viewport: { width: 1280, height: 800 }, locale: "en-GB", colorScheme: "light" },
    },
    {
      name: "phone, Romanian, dark",
      use: { ...phone, ...(firefox ? {} : { isMobile }), locale: "ro-RO", colorScheme: "dark" },
    },
  ],
});
