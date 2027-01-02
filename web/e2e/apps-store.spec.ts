import { execFile } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

import { check, expect, signOut, test, testPrograms } from "./server";
import { Site } from "./site";

const run = promisify(execFile);

/** The website has Uptime Kuma, and Jellyfin with full rights, which must be refused. */
const withApps = test.extend<{ site: Site; offer: (kuma: string) => Promise<void> }>({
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
  /** The website has another version of Uptime Kuma now, and acasad asks again. */
  offer: async ({ site, server }, use) =>
    use(async (kuma) => {
      await run(join(testPrograms, "testsite"), ["-folder", site.folder, "-apps", "-kuma", kuma]);
      await server.switchOff();
      await server.switchOn();
    }),
});

withApps(
  "an update that doesn't work goes back, and the next one works",
  async ({ page, server, offer, texts }) => {
    await server.claim(page);
    await offer("2.5.12");
    await page.goto("/apps/uptime-kuma");
    await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    const state = page.locator("#app-state");
    await expect(state).toHaveText(texts.appRunning);
    const version = page.locator("dl").first();
    await expect(version).toContainText("2.5.12");
    const address =
      (await page.getByRole("link", { name: texts.widgetAppsOpen }).getAttribute("href")) ?? "";

    await offer("2.5.99");
    await page.goto("/apps");
    const card = page.getByRole("listitem").filter({ hasText: "Uptime Kuma" });
    await expect(card.getByText(texts.storeUpdateBadge, { exact: true })).toBeVisible();
    await card.getByRole("link", { name: "Uptime Kuma" }).click();
    const update = (to: string) =>
      page.getByRole("button", { name: texts.appUpdateButton.replace("{version}", to) });
    await expect(update("2.5.99")).toBeVisible();
    await check(page);
    await update("2.5.99").click();
    await expect(state).toHaveText(texts.appUpdating);
    await expect(update("2.5.99")).toBeHidden();
    await check(page);
    await expect.poll(async () => (await page.request.get(address)).status()).toBe(503);
    await expect(page.getByText(texts.errorAppUpdateFailed)).toBeVisible();
    await expect(state).toHaveText(texts.appRunning);
    await expect(version).toContainText("2.5.12");
    await expect(
      page.getByText(texts.appUpdateLast.replace("{reason}", texts.errorHealthCheckFailed)),
    ).toBeVisible();
    await expect.poll(async () => (await page.request.get(address)).status()).toBe(502);
    await check(page);
    await page.goto("/alerts");
    await expect(
      page.getByText(texts.alertAppUpdateFailedTitle.replace("{name}", "Uptime Kuma")).first(),
    ).toBeVisible();

    await offer("2.5.13");
    await page.goto("/apps/uptime-kuma");
    await update("2.5.13").click();
    await expect(page.getByText(texts.appUpdated.replace("{name}", "Uptime Kuma"))).toBeVisible();
    await expect(version).toContainText("2.5.13");
    await expect(page.getByText(texts.errorAppUpdateFailed)).toBeHidden();
    await expect(update("2.5.13")).toBeHidden();
  },
);

withApps(
  "the life of an app: install, open, stop, start, uninstall, install again and delete",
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
    await expect(card.getByRole("link", { name: texts.widgetAppsOpen })).toBeVisible();
    await check(page);

    await card.getByRole("link", { name: "Uptime Kuma" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Uptime Kuma" })).toBeVisible();
    const state = page.locator("#app-state");
    await expect(state).toHaveText(texts.appRunning);
    await check(page);

    // The way to the app is open, and only for somebody who is signed in. Nothing
    // answers behind it here, because --fake runs no containers.
    const open = page.getByRole("link", { name: texts.widgetAppsOpen });
    const address = (await open.getAttribute("href")) ?? "";
    expect(Number(new URL(address).port)).toBeGreaterThanOrEqual(8100);
    expect((await page.request.get(address)).status()).toBe(502);
    expect((await fetch(address)).status).toBe(401);

    // If the container stops outside acasa while its gateway door stays open,
    // the detail screen offers Start instead of a broken Open link.
    await page.route("**/api/v1/store/apps/uptime-kuma", async (route) => {
      const response = await route.fetch();
      const body = await response.json();
      await route.fulfill({ response, json: { ...body, state: "stopped" } });
    });
    await page.reload();
    await expect(state).toHaveText(texts.appStateStopped);
    await expect(open).toBeHidden();
    await expect(
      page.getByRole("button", { name: texts.appStartButton, exact: true }),
    ).toBeVisible();
    await page.unroute("**/api/v1/store/apps/uptime-kuma");
    await page.reload();
    await expect(state).toHaveText(texts.appRunning);

    const more = page.getByRole("button", { name: texts.appMore });
    await more.click();
    await page.getByRole("menuitem", { name: texts.appStopButton }).click();
    await expect(state).toHaveText(texts.appStateStopped);
    await expect(open).toBeHidden();
    expect((await page.request.get(address)).status()).toBe(503);
    await expect(page.getByText(texts.appStopped.replace("{name}", "Uptime Kuma"))).toBeVisible();
    await page.getByRole("button", { name: texts.appStartButton, exact: true }).click();
    await expect(state).toHaveText(texts.appRunning);
    await expect(open).toHaveAttribute("href", address);

    // Uninstalling asks first, and the menu works with the keyboard.
    await more.focus();
    await page.keyboard.press("Enter");
    const remove = page.getByRole("menuitem", { name: texts.storeUninstallButton });
    await expect(page.getByRole("menuitem").first()).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(remove).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(more).toBeFocused();
    await page.keyboard.press("Enter");
    await page.keyboard.press("ArrowDown");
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
    const icon = page.locator("main").getByRole("link", { name: /Uptime Kuma/ });
    await icon.click();

    // Its data goes only with the password.
    await more.click();
    await page.getByRole("menuitem", { name: texts.appDeleteItem }).click();
    await expect(question.getByText(texts.appDeleteText)).toBeVisible();
    await check(page);
    const password = question.getByLabel(texts.passwordLabel, { exact: true });
    await password.fill("not the right one");
    await question.getByRole("button", { name: texts.appDeleteButton }).click();
    await expect(question.getByRole("alert")).toBeVisible();
    await password.fill(server.owner.password);
    await question.getByRole("button", { name: texts.appDeleteButton }).click();
    await expect(question).toBeHidden();
    await expect(page.getByText(texts.appDeleted.replace("{name}", "Uptime Kuma"))).toBeVisible();
    await expect(state).toBeEmpty();
    await expect(more).toBeHidden();
    await expect(
      page.getByRole("button", { name: texts.storeInstallButton, exact: true }),
    ).toBeVisible();
  },
);

withApps(
  "an app that runs says when another program has its port",
  async ({ page, server, texts }) => {
    await server.claim(page);
    await page.goto("/apps/uptime-kuma");
    await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    const open = page.getByRole("link", { name: texts.widgetAppsOpen });
    const { port } = new URL((await open.getAttribute("href")) ?? "");

    await server.switchOff();
    const other = createServer().listen(Number(port), "0.0.0.0");
    // The server of the test beside this one can be faster, and that is as good.
    await once(other, "listening").catch(() => {});
    await server.switchOn();
    await page.reload();
    const state = page.locator("#app-state");
    await expect(state).toHaveText(texts.appPortTaken);
    await expect(open).toBeHidden();
    await check(page);

    await new Promise((closed) => other.close(closed));
    const start = page.getByRole("button", { name: texts.appStartButton, exact: true });
    await expect(async () => {
      if (await start.isVisible()) await start.click();
      await expect(open).toBeVisible({ timeout: 2000 });
    }).toPass({ timeout: 20_000 });
    await expect(state).toHaveText(texts.appRunning);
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

withApps(
  "a member sees only an app that they were given, and can't change it",
  async ({ page, server, texts }) => {
    await server.claim(page);
    await page.goto("/apps/uptime-kuma");
    await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
    await expect(page.locator("#app-state")).toHaveText(texts.appRunning);
    await server.addMember();
    await page.reload();
    const ion = page.getByRole("switch", { name: server.member.name });
    const saved = page.waitForResponse((r) => r.request().method() === "PUT");
    await ion.click();
    expect((await saved).ok()).toBe(true);
    await signOut(page, texts);
    const answer = await page.request.post("/api/v1/session", { data: server.member });
    expect(answer.ok()).toBe(true);

    await page.goto("/apps/uptime-kuma");
    await expect(page.locator("#app-state")).toHaveText(texts.appRunning);
    await expect(page.getByRole("button", { name: texts.appStopButton, exact: true })).toBeHidden();
    await expect(page.getByRole("button", { name: texts.appMore })).toBeHidden();
    await expect(page.getByRole("link", { name: texts.widgetAppsOpen })).toBeVisible();
    await check(page);
    await page.goto("/apps/jellyfin");
    await expect(page.getByRole("alert")).toHaveText(texts.errorAppNotFound);
    await page.goto("/apps");
    await expect(page.getByRole("link", { name: "Uptime Kuma" })).toBeVisible();
    await expect(page.getByRole("link", { name: "Jellyfin" })).toBeHidden();
    await check(page);
  },
);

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
  await expect(page.getByRole("heading", { level: 1, name: "photos" })).toBeVisible();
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
  await expect(page.getByRole("heading", { level: 1, name: "photos" })).toBeVisible();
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
