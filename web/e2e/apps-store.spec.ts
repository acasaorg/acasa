import { execFile } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

import { check, expect, signOut, test, testPrograms } from "./server";
import { Site } from "./site";

const run = promisify(execFile);

/** The website has Uptime Kuma, and Jellyfin with full rights, which must be refused. */
const withApps = test.extend<{ site: Site }>({
  // oxlint-disable-next-line no-empty-pattern -- Playwright wants a pattern here
  site: async ({}, use) => {
    const folder = await mkdtemp(join(tmpdir(), "acasa-site-"));
    await run(join(testPrograms, "testsite"), ["-folder", folder, "-apps"]);
    const site = new Site(folder);
    await use(site);
    await site.close();
    await rm(folder, { recursive: true });
  },
  releases: async ({ site }, use) => use(await site.listen()),
});

withApps(
  "the life of an app: install, stop, start, uninstall and install again",
  async ({ page, server, site, texts }) => {
    await server.claim(page);
    await page.goto("/apps");
    const card = page.getByRole("listitem").filter({ hasText: "Uptime Kuma" });
    await expect(card).toBeVisible();
    await check(page);
    await page.getByRole("button", { name: texts.storeCategoryInstalled, exact: true }).click();
    await expect(page.getByText(texts.storeNoneInstalled)).toBeVisible();
    await page.getByRole("button", { name: texts.storeShowAll }).click();

    // While it works, every page says so, also one that is loaded again.
    const wait = Promise.withResolvers<undefined>();
    site.gate = wait.promise;
    await card.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    await expect(card.getByRole("status")).toHaveText(texts.appInstalling);
    await page.reload();
    await expect(card.getByRole("status")).toHaveText(texts.appInstalling);
    await check(page);
    wait.resolve(undefined);
    await expect(card.getByText(texts.appRunning)).toBeVisible();
    await check(page);

    await card.getByRole("link", { name: "Uptime Kuma" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Uptime Kuma" })).toBeVisible();
    const state = page.locator("#app-state");
    await expect(state).toHaveText(texts.appRunning);
    await check(page);
    await page.getByRole("button", { name: texts.appStopButton, exact: true }).click();
    await expect(state).toHaveText(texts.appStateStopped);
    await expect(page.getByText(texts.appStopped.replace("{name}", "Uptime Kuma"))).toBeVisible();
    await page.getByRole("button", { name: texts.appStartButton, exact: true }).click();
    await expect(state).toHaveText(texts.appRunning);

    // Uninstalling asks first, and the menu works with the keyboard.
    const more = page.getByRole("button", { name: texts.appMore });
    await more.focus();
    await page.keyboard.press("Enter");
    const remove = page.getByRole("menuitem", { name: texts.storeUninstallButton });
    await expect(remove).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(more).toBeFocused();
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
    const question = page.getByRole("dialog");
    await expect(question.getByText(texts.appRemoveText)).toBeVisible();
    await check(page);
    await question.getByRole("button", { name: texts.cancel }).click();
    await expect(state).toHaveText(texts.appRunning);
    await more.click();
    await remove.click();
    await question.getByRole("button", { name: texts.storeUninstallButton }).click();
    await expect(state).toHaveText(texts.appDataKept);

    await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    await expect(state).toHaveText(texts.appRunning);
    await page.getByRole("link", { name: texts.navHome, exact: true }).click();
    await expect(page.locator("main").getByRole("link", { name: /Uptime Kuma/ })).toBeVisible();
  },
);

withApps(
  "an app that wants full rights is refused, and nothing stays",
  async ({ page, server, texts }) => {
    await server.claim(page);
    await page.goto("/apps/jellyfin");
    await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    await expect(page.getByRole("alert")).toHaveText(texts.errorForbiddenCapabilities);
    await expect(page.getByText(texts.storeInstalledBadge, { exact: true })).toBeHidden();
    await check(page);
  },
);

withApps("a member sees how an app is, and can't change it", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/apps/uptime-kuma");
  await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
  await expect(page.locator("#app-state")).toHaveText(texts.appRunning);
  await server.addMember();
  await signOut(page, texts);
  const answer = await page.request.post("/api/v1/session", { data: server.member });
  expect(answer.ok()).toBe(true);

  await page.goto("/apps/uptime-kuma");
  await expect(page.locator("#app-state")).toHaveText(texts.appRunning);
  await expect(page.getByRole("button", { name: texts.appStopButton, exact: true })).toBeHidden();
  await expect(page.getByRole("button", { name: texts.appMore })).toBeHidden();
  await page.goto("/apps/jellyfin");
  await expect(page.getByRole("heading", { level: 1, name: "Jellyfin" })).toBeVisible();
  await expect(
    page.getByRole("button", { name: texts.storeInstallButton, exact: true }),
  ).toBeHidden();
  await check(page);
});

withApps(
  "without the website, the store says why nothing can be installed",
  async ({ page, server, site, texts }) => {
    site.isDown = true;
    await server.claim(page);
    await page.goto("/apps");
    await expect(page.getByRole("alert")).toHaveText(texts.errorCatalogueUnavailable);
    await expect(
      page.getByRole("button", { name: texts.storeInstallButton, exact: true }),
    ).toBeHidden();
    await check(page);
  },
);

test("a version without the key of the list says so, and shows what is new in an app", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");
  await page.getByRole("link", { name: texts.navApps, exact: true }).click();
  await expect(page.getByText(texts.storeOffersNone)).toBeVisible();
  await expect(
    page.getByRole("button", { name: texts.storeInstallButton, exact: true }),
  ).toBeHidden();
  await page.getByRole("button", { name: texts.storeCategoryMonitoring, exact: true }).click();
  await expect(page.getByText("Jellyfin", { exact: true })).toBeHidden();

  await page.getByRole("link", { name: /Uptime Kuma/ }).click();
  await expect(page.getByRole("heading", { name: texts.storeWhatsNewTitle })).toBeVisible();
  await expect(page.getByText(texts.storeBreakingBadge)).toBeVisible();
  await expect(page.getByRole("link", { name: texts.storeViewGithubRelease })).toBeVisible();
  const older = page.getByRole("button", { name: /2\.5\.12/ });
  await expect(older).toHaveAttribute("aria-expanded", "false");
  await older.click();
  await expect(older).toHaveAttribute("aria-expanded", "true");
  await check(page);
});

test("an admin decides which member may open an app", async ({ page, server }) => {
  await server.claim(page);
  await server.addMember();
  await server.addApp("photos", 9);
  await page.goto("/apps/photos");
  const ion = page.getByRole("switch", { name: server.member.name });
  await expect(ion).not.toBeChecked();
  await check(page);
  const saved = page.waitForResponse((r) => r.request().method() === "PUT");
  await ion.click();
  await expect(ion).toBeChecked();
  expect((await saved).ok()).toBe(true);
  await page.reload();
  await expect(ion).toBeChecked();
  await ion.focus();
  await page.keyboard.press("Space");
  await expect(ion).not.toBeChecked();
});

test("the icon moves to the page of the app, which takes clicks at once", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await server.addApp("photos", 9);
  await page.goto("/");
  await page.getByRole("link", { name: "photos" }).click();
  await expect(page.getByRole("heading", { name: "photos" })).toBeVisible();
  const [time = 0] = await page.evaluate(() =>
    document
      .getAnimations()
      .filter((a) => !(a instanceof CSSTransition || a instanceof CSSAnimation))
      .map((a) => Number(a.effect?.getTiming().duration)),
  );
  expect(time).toBeGreaterThan(100);
  expect(time).toBeLessThanOrEqual(240);
  await page.getByRole("link", { name: texts.storeBackToStore }).click();
  await expect(page.getByRole("heading", { level: 1, name: texts.storeTitle })).toBeVisible();

  // Playwright can't set this in Firefox.
  await page.addInitScript(() => {
    const real = window.matchMedia.bind(window);
    window.matchMedia = (query) => real(query.includes("reduced-motion") ? "all" : query);
  });
  await page.goto("/");
  await page.getByRole("link", { name: "photos" }).click();
  await expect(page.getByRole("heading", { name: "photos" })).toBeVisible();
  const moving = await page.evaluate(
    () =>
      document
        .getAnimations()
        .filter((a) => !(a instanceof CSSTransition || a instanceof CSSAnimation)).length,
  );
  expect(moving).toBe(0);
});

test("an app icon has a menu: right button, keyboard and a long press", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await server.addApp("photos", 9);
  await page.goto("/");
  const icon = page.getByRole("link", { name: "photos" });
  const menu = page.getByRole("menu", { name: "photos" });
  const open = menu.getByRole("menuitem", { name: texts.widgetAppsOpen });

  await icon.click({ button: "right" });
  await expect(open).toBeFocused();
  await expect(open).toHaveAttribute("href", /:\d+\/$/);
  await check(page);
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(icon).toBeFocused();

  await page.keyboard.press("Shift+F10");
  await expect(menu).toBeVisible();
  await page.keyboard.press("Escape");

  // A finger that stays opens the menu, and letting go doesn't open the page as well.
  const finger = { pointerType: "touch", bubbles: true, clientX: 60, clientY: 300 };
  await icon.dispatchEvent("pointerdown", finger);
  await expect(menu).toBeVisible();
  await icon.dispatchEvent("pointerup", finger);
  await icon.dispatchEvent("click");
  await expect(page).toHaveURL(/\/$/);
  await expect(menu).toBeVisible();

  await menu.getByRole("menuitem", { name: texts.appDetails }).click();
  await expect(page.getByRole("heading", { level: 1, name: "photos" })).toBeVisible();
});
