import { check, expect, test } from "./server";

test("guided onboarding walks through HTTPS posture and server addresses", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");

  // Step 2: HTTPS posture orientation appears on first visit.
  await expect(page.getByRole("heading", { name: texts.onboardingSecurityTitle })).toBeVisible();
  await check(page);

  await page.getByRole("button", { name: texts.onboardingContinue }).click();
  await expect(page.getByRole("heading", { name: texts.onboardingReadyTitle })).toBeVisible();
  await check(page);

  await page.getByRole("button", { name: texts.onboardingFinish }).click();
  await expect(page.getByRole("heading", { name: texts.onboardingReadyTitle })).toBeHidden();

  // Persisted on the server: reloading does not show onboarding again.
  await page.reload();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.onboardingSecurityTitle })).toBeHidden();
});

test("customizable Home screen shows live widgets and persists changes on the server", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");

  // Curated default Home widgets are visible.
  await expect(page.getByRole("heading", { name: texts.processorTitle })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.memoryTitle })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.navStorage })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.homeWidgetNetwork })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.homeLastBackup })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.homeWidgetAddresses })).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.appsTitle })).toBeVisible();

  // Open Customize Home drawer, hide Backups, close, and verify persistence across reload.
  await page.getByRole("button", { name: texts.homeCustomize }).click();
  const drawer = page.getByRole("dialog");
  await expect(drawer.getByRole("heading", { name: texts.homeCustomizeTitle })).toBeVisible();
  await check(page);

  const backupsToggle = drawer.getByRole("checkbox", { name: texts.homeWidgetBackups });
  await expect(backupsToggle).toBeChecked();
  await backupsToggle.uncheck();
  await drawer.getByRole("button", { name: texts.closeLabel }).first().click();

  await expect(page.getByRole("heading", { name: texts.homeLastBackup })).toBeHidden();

  await page.reload();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(page.getByRole("heading", { name: texts.homeLastBackup })).toBeHidden();

  // Reset restores Backups widget.
  await page.getByRole("button", { name: texts.homeCustomize }).click();
  const backup = page.getByRole("heading", { name: texts.homeLastBackup });
  const reset = page.getByRole("button", { name: texts.homeCustomizeReset });
  await reset.click();
  await expect(backup).toBeVisible();

  // The message stays while the pointer is on it, and takes it back.
  await expect(page.getByText(texts.homeResetDone)).toBeVisible();
  await check(page);
  await page.getByRole("button", { name: texts.undo }).click();
  await expect(backup).toBeHidden();
  await expect(page.getByText(texts.homeResetDone)).toBeHidden();
  await page.reload();
  await expect(page.getByRole("button", { name: texts.homeCustomize })).toBeVisible();
  await expect(backup).toBeHidden();

  await page.getByRole("button", { name: texts.homeCustomize }).click();
  await reset.click();
  await expect(backup).toBeVisible();
});

test("the server has the name of the device, and a default theme that stays", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  // An earlier version let an admin type another name. It is kept, and not shown.
  const saved = await page.request.patch("/api/v1/settings", {
    data: { server_name: "My Homelab", default_backdrop: "rose" },
  });
  expect(saved.ok()).toBe(true);
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "acasa-home" })).toBeVisible();
  await page.goto("/settings");
  await expect(page.getByText("acasa-home")).toBeVisible();
  await check(page);

  await page.getByRole("link", { name: texts.settingsSectionAppearance }).click();
  const theme = page.getByRole("group", { name: texts.settingsDefaultThemeLabel });
  await theme.getByRole("button", { name: texts.themeDark }).click();
  await expect(page.locator("html")).toHaveCSS("color-scheme", "dark");
  await check(page);
  await expect
    .poll(async () => (await page.request.get("/api/v1/settings")).json())
    .toMatchObject({ server_name: "My Homelab", default_backdrop: "rose", default_theme: "dark" });
  await page.reload();
  await expect(theme.getByRole("button", { name: texts.themeDark })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
});
