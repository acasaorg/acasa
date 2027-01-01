import { check, expect, signOut, test } from "./server";

test("browse App Store, inspect What's New timeline, install, edit .env & Compose override, and rollback", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");

  // Open App Store via the navigation rail.
  await page.getByRole("link", { name: texts.navApps, exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: texts.storeTitle })).toBeVisible();
  await expect(page.getByText("Jellyfin", { exact: true })).toBeVisible();
  await expect(page.getByText("Uptime Kuma", { exact: true })).toBeVisible();
  await check(page);

  // Filter by Monitoring category and inspect Uptime Kuma's breaking version timeline.
  await page.getByRole("button", { name: texts.storeCategoryMonitoring, exact: true }).click();
  await expect(page.getByText("Uptime Kuma", { exact: true })).toBeVisible();
  await expect(page.getByText("Jellyfin", { exact: true })).toBeHidden();

  await page.getByRole("link", { name: /Uptime Kuma/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Uptime Kuma" })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.storeWhatsNewTitle })).toBeVisible();
  await expect(page.getByText(texts.storeBreakingBadge)).toBeVisible();
  await expect(page.getByRole("link", { name: texts.storeViewGithubRelease })).toBeVisible();
  await check(page);

  // Expand an older release in the vertical timeline.
  const olderToggle = page.getByRole("button", { name: /Version 2\.5\.12/ });
  await expect(olderToggle).toHaveAttribute("aria-expanded", "false");
  await olderToggle.click();
  await expect(olderToggle).toHaveAttribute("aria-expanded", "true");

  // Return to App Store and open Jellyfin.
  await page.getByRole("link", { name: texts.storeBackToStore }).click();
  await page.getByRole("link", { name: /Jellyfin/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Jellyfin" })).toBeVisible();

  // Install Jellyfin.
  await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
  await expect(page.getByText(texts.storeInstalledBadge, { exact: true })).toBeVisible();
  await expect(page.getByText(texts.storeModeCurated)).toBeVisible();

  // Open Environment (.env) tab: values are visible and editable by admin.
  await page.getByRole("button", { name: texts.storeTabEnv }).click();
  const tzField = page.getByLabel("TZ");
  await expect(tzField).toBeVisible();
  await expect(tzField).toHaveValue("UTC");
  await tzField.fill("Europe/Bucharest");
  await page.getByRole("button", { name: texts.storeEnvSave }).click();
  await expect(page.getByText(texts.storeEnvSaved)).toBeVisible();

  // Switch to Docker Compose tab and layer compose.override.yaml.
  await page.getByRole("button", { name: texts.storeTabCompose }).click();
  await page.getByRole("button", { name: texts.storeComposeAddOverride }).click();
  await expect(page.getByRole("button", { name: "compose.override.yaml" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  const composeBox = page.getByRole("textbox", { name: "compose.override.yaml" });
  await composeBox.fill("services:\n  jellyfin:\n    environment:\n      LOG_LEVEL: debug\n");
  await page.getByRole("button", { name: texts.storeComposeInspect }).click();
  await expect(page.getByText(texts.storeComposeNoWarnings)).toBeVisible();

  await page.getByRole("button", { name: texts.storeEnvSave }).click();
  await expect(page.getByText(texts.storeModeOverride, { exact: true })).toBeVisible();

  // Rollback button is available and restores previous mode.
  const more = page.getByRole("button", { name: texts.appMore });
  await more.click();
  await check(page);
  await page.getByRole("menuitem", { name: /Roll back to/ }).click();
  await expect(page.getByText(texts.storeModeCurated, { exact: true })).toBeVisible();

  // Home Apps widget displays installed Jellyfin stack.
  await page.getByRole("link", { name: texts.navHome, exact: true }).click();
  await expect(page.locator("main").getByRole("link", { name: /Jellyfin/ })).toBeVisible();
});

test("create a custom app with PR callout, capability confirmation, and phone accessibility", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/apps");

  await page.getByRole("button", { name: new RegExp(texts.storeCustomButton) }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText(texts.storeCustomPrCallout)).toBeVisible();
  await expect(dialog.getByRole("link", { name: texts.storeCustomPrLink })).toBeVisible();
  await check(page);

  await dialog.getByLabel(texts.storeCustomIdLabel).fill("custom-net");
  await dialog.getByLabel(texts.storeCustomNameLabel).fill("Custom Net");
  await dialog
    .getByLabel(texts.storeTabCompose)
    .fill("services:\n  app:\n    image: nginx:alpine\n    network_mode: host\n");

  // Submitting elevated host_network without confirmation is refused with a clear prompt.
  await dialog.getByRole("button", { name: texts.storeCustomCreate }).click();
  await expect(dialog.getByRole("alert")).toHaveText(texts.errorCapabilitiesRequired);

  // Confirming elevated capabilities succeeds and opens the new app page.
  await dialog.getByLabel(texts.storeComposeConfirmCheck).check();
  await dialog.getByRole("button", { name: texts.storeCustomCreate }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Custom Net" })).toBeVisible();
  await expect(page.getByText(texts.storeModeCustom, { exact: true })).toBeVisible();

  // Verify phone-width layout passes axe and zero-overflow checks.
  await page.setViewportSize({ width: 390, height: 844 });
  await check(page);
});

test("members can browse the App Store and changelog without seeing admin .env or Compose controls", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);

  // Admin installs Jellyfin and sets an env value.
  await page.goto("/apps/jellyfin");
  await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
  await expect(page.getByText(texts.storeInstalledBadge, { exact: true })).toBeVisible();

  // Add a member account and sign in as the member.
  await server.addMember();
  await signOut(page, texts);
  const loginRes = await page.request.post("/api/v1/session", { data: server.member });
  expect(loginRes.ok()).toBe(true);

  // Member visits App Store: sees Jellyfin, no admin action buttons.
  await page.goto("/apps");
  await expect(page.getByRole("heading", { level: 1, name: texts.storeTitle })).toBeVisible();
  await expect(page.locator("main").getByText("Jellyfin", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", { name: new RegExp(texts.storeCustomButton) }),
  ).toBeHidden();
  await expect(page.getByRole("button", { name: texts.storeExportButton })).toBeHidden();

  // Member visits Jellyfin detail: sees changelog, never sees .env or Compose tabs.
  await page
    .locator("main")
    .getByRole("link", { name: /Jellyfin/ })
    .click();
  await expect(page.getByRole("heading", { level: 1, name: "Jellyfin" })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.storeWhatsNewTitle })).toBeVisible();
  await expect(page.getByRole("button", { name: texts.storeTabEnv })).toBeHidden();
  await expect(page.getByRole("button", { name: texts.storeTabCompose })).toBeHidden();
  await expect(page.getByRole("button", { name: texts.appMore })).toBeHidden();

  // Confirm API payload strips env_text and compose_files for members.
  const apiRes = await page.request.get("/api/v1/store/apps/jellyfin");
  expect(apiRes.ok()).toBe(true);
  const detail: { installed?: { env_text?: string; compose_files?: unknown[] } } =
    await apiRes.json();
  expect(detail.installed?.env_text ?? "").toBe("");
  expect(detail.installed?.compose_files ?? []).toEqual([]);
});

test("uninstalling asks first, and the menu works with the keyboard", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/apps/jellyfin");
  await page.getByRole("button", { name: texts.storeInstallButton, exact: true }).click();
  await expect(page.getByText(texts.appNotRunning)).toBeVisible();

  const more = page.getByRole("button", { name: texts.appMore });
  await more.focus();
  await page.keyboard.press("Enter");
  const remove = page.getByRole("menuitem", { name: texts.storeUninstallButton });
  await expect(remove).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(remove).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(more).toBeFocused();

  await page.keyboard.press("Enter");
  await page.keyboard.press("Enter");
  const question = page.getByRole("dialog");
  await expect(question.getByText(texts.appRemoveText)).toBeVisible();
  await check(page);
  await question.getByRole("button", { name: texts.cancel }).click();
  await expect(page.getByText(texts.storeInstalledBadge, { exact: true })).toBeVisible();

  await more.click();
  await remove.click();
  await question.getByRole("button", { name: texts.storeUninstallButton }).click();
  await expect(page.getByRole("button", { name: texts.storeInstallButton })).toBeVisible();
  await expect(page.getByText(texts.appRemoved.replace("{name}", "Jellyfin"))).toBeVisible();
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

test("the store installs from a card, and shows what is installed", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/apps");
  const card = page.getByRole("listitem").filter({ hasText: "Jellyfin" });
  await expect(card).toBeVisible();
  await check(page);

  await page.getByRole("button", { name: texts.storeCategoryInstalled, exact: true }).click();
  await expect(page.getByText(texts.storeNoneInstalled)).toBeVisible();
  await check(page);
  await page.getByRole("button", { name: texts.storeShowAll }).click();

  // While it works, the card says so.
  const wait = Promise.withResolvers<undefined>();
  await page.route("**/api/v1/store/apps/jellyfin/install", async (route) => {
    await wait.promise;
    await route.continue();
  });
  await card.getByRole("button", { name: texts.storeInstallButton }).click();
  await expect(card.getByRole("status")).toHaveText(texts.appInstalling);
  wait.resolve(undefined);
  await expect(card.getByText(texts.appNotRunning)).toBeVisible();
  await expect(page.getByText(texts.appInstalled.replace("{name}", "Jellyfin"))).toBeVisible();
  await check(page);

  await page.getByRole("button", { name: texts.storeCategoryInstalled, exact: true }).click();
  await expect(page.getByRole("main").getByRole("listitem")).toHaveCount(1);
  // The whole card leads to the page of the app.
  await card.click({ position: { x: 20, y: 20 } });
  await expect(page.getByRole("heading", { level: 1, name: "Jellyfin" })).toBeVisible();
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
