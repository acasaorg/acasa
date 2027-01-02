import { check, expect, test } from "./server";

test("Home shows hardware specs and live Remote Access pill, and the settings configure Tailscale & Headscale", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");

  // Hardware specs strip is visible on the Home hero card.
  await expect(page.getByRole("term").filter({ hasText: texts.specsCpu })).toBeVisible();
  await expect(page.getByText("AMD Ryzen 5 5600G")).toBeVisible();
  await expect(page.getByRole("term").filter({ hasText: texts.specsMemory })).toBeVisible();
  await expect(page.getByRole("term").filter({ hasText: texts.specsUptime })).toBeVisible();
  await expect(page.locator("main").getByRole("link", { name: texts.remoteOff })).toBeVisible();
  await check(page);

  // Clicking the Remote Access status pill leads to that part of the settings.
  await page.locator("main").getByRole("link", { name: texts.remoteOff }).click();
  await expect(page).toHaveURL(/\/settings\/remote$/);
  await expect(
    page.getByRole("heading", { level: 2, name: texts.settingsRemoteTitle }),
  ).toBeVisible();

  // Extensible provider picker shows Tailscale, Headscale, and Coming soon slots for NetBird & Pangolin.
  await expect(page.getByRole("button", { name: /Tailscale/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /Headscale/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /NetBird/ })).toBeDisabled();
  await expect(page.getByRole("button", { name: /Pangolin/ })).toBeDisabled();
  await check(page);

  // 1. Tailscale interactive sign-in (blank auth key) displays sign-in link.
  const password = page.getByLabel(texts.passwordLabel, { exact: true });
  const connect = page.getByRole("button", { name: texts.settingsRemoteConnect, exact: true });
  await page.getByLabel(texts.settingsRemoteHostnameLabel).fill("my-homelab");
  await password.fill("not the right one");
  await connect.click();
  await expect(page.getByRole("alert")).toHaveText(texts.errorWrongSignIn);
  await password.fill(server.owner.password);
  await connect.click();
  await expect(page.getByRole("link", { name: texts.settingsRemoteOpenSignIn })).toBeVisible();

  // 2. Tailscale with transient auth key connects immediately and updates Home pill.
  await page.getByLabel(texts.settingsRemoteAuthKeyLabel).fill("tskey-auth-demo-key");
  await password.fill(server.owner.password);
  await connect.click();
  await expect(page.getByText("https://my-homelab.tailnet.ts.net")).toBeVisible();

  await page.getByRole("link", { name: texts.navHome, exact: true }).click();

  // 3. Switch to Headscale -> Host Control Plane (+ Headplane) and verify stack provisioning.
  await page
    .locator("main")
    .getByRole("link", { name: /Tailscale connected/ })
    .click();
  await page.getByRole("button", { name: /Headscale/ }).click();
  await page.getByRole("button", { name: texts.settingsRemoteHeadscaleControlPlane }).click();
  await expect(page.getByText(texts.settingsRemoteControlPlaneNotice)).toBeVisible();
  await page.getByLabel(texts.settingsRemoteControlUrlLabel).fill("https://hs.example.com");
  await page.getByLabel(texts.settingsRemoteBaseDomainLabel).fill("home.internal");
  await password.fill(server.owner.password);
  await connect.click();
  await expect(page.getByText("http://my-homelab.home.internal")).toBeVisible();
  await expect(page.getByText("https://hs.example.com")).toBeVisible();

  // Disconnect works cleanly.
  await page.getByRole("button", { name: texts.settingsRemoteDisconnect }).click();
  const question = page.getByRole("dialog");
  await check(page);
  await question.getByLabel(texts.passwordLabel, { exact: true }).fill(server.owner.password);
  await question.getByRole("button", { name: texts.settingsRemoteDisconnect }).click();
  await expect(page.getByText(/Headscale disconnected/)).toBeVisible();
});

test("every part of the settings has its own address, and a way back", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");
  await page.getByRole("link", { name: texts.navSettings, exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: texts.navSettings })).toBeFocused();
  await check(page);

  // All parts, one group, and only what the search finds.
  const parts = page.getByRole("main").getByRole("listitem");
  await expect(parts).toHaveCount(11);
  await page.getByRole("button", { name: texts.settingsGroupHelp }).click();
  await expect(parts).toHaveCount(2);
  await page.getByRole("button", { name: texts.storeCategoryAll }).click();
  const search = page.getByRole("searchbox", { name: texts.settingsSearch });
  await search.pressSequentially(texts.languageLabel.toUpperCase());
  await expect(parts).toHaveCount(1);
  await search.pressSequentially("zzz");
  await expect(page.getByText(texts.settingsSearchNothing)).toBeVisible();
  await search.press("ControlOrMeta+a");
  await search.press("Delete");

  await parts.getByRole("link", { name: texts.settingsSectionAppearance }).click();
  const appearance = page.getByRole("heading", {
    level: 2,
    name: texts.settingsSectionAppearance,
  });
  await expect(appearance).toBeFocused();
  await expect(page).toHaveURL(/\/settings\/appearance$/);
  await check(page);
  await page.reload();
  await expect(appearance).toBeVisible();
  await page.getByRole("link", { name: texts.settingsBack }).click();
  await expect(parts).toHaveCount(11);
  await page.goBack();
  await expect(appearance).toBeVisible();

  for (const part of ["account", "people", "language", "disks", "backups", "about"]) {
    await page.goto(`/settings/${part}`);
    await expect(page.getByRole("link", { name: texts.settingsBack })).toBeVisible();
    await check(page);
  }
});

test("links of earlier versions lead to the same settings", async ({ page, server }) => {
  await server.claim(page);
  for (const [before, now] of [
    ["/settings?section=remote", "remote"],
    ["/settings?section=general", "about"],
    ["/settings?section=users", "people"],
    ["/settings?section=storage", "disks"],
    ["/account", "account"],
    ["/updates", "updates"],
    ["/alerts/channels", "notifications"],
  ] as const) {
    await page.goto(before);
    await expect(page).toHaveURL(new RegExp(`/settings/${now}$`));
  }
});

test("a member sees only their own settings", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.addMember();
  await page.request.post("/api/v1/session", { data: server.member });
  await page.goto("/");
  await expect(page.getByText("AMD Ryzen 5 5600G")).toBeVisible();
  expect((await page.request.get("/api/v1/remote-access/config")).status()).toBe(403);

  await page.getByRole("link", { name: texts.navSettings, exact: true }).click();
  await expect(page.getByRole("main").getByRole("listitem")).toHaveCount(4);
  await check(page);
  await page.goto("/settings/remote");
  await expect(page).toHaveURL(/\/settings$/);
});
