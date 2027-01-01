import { randomBytes } from "node:crypto";
import { createServer } from "node:http";

import type { Page } from "@playwright/test";

import { check, expect, type Server, signOut, test, type Texts } from "./server";

/** How much memory is in use. Only admins see it, through the live connection. */
const numbers = (page: Page, texts: Texts) =>
  page.getByRole("link", { name: new RegExp(`^${texts.memoryTitle}.*%`) });

test("the first person sets the server up", async ({ page, server, texts }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.setupTitle })).toBeVisible();
  await check(page);

  const code = page.getByLabel(texts.setupCodeLabel);
  await code.fill("aaaa-aaaa-aaaa");
  await page.getByLabel(texts.nameLabel).fill("Ana");
  await page.getByLabel(texts.passwordLabel, { exact: true }).fill(server.owner.password);
  await page.getByRole("button", { name: texts.setupButton }).click();
  await expect(code).toHaveAccessibleDescription(texts.errorWrongSetupCode);
  await check(page);

  await code.fill(server.code.toLowerCase());
  await page.getByRole("button", { name: texts.setupButton }).click();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(numbers(page, texts)).toBeVisible(); // through the live connection
  await check(page);
});

test("signing in with the keyboard only", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await signOut(page, texts);
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
  await check(page);

  await page.reload();
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
  await page.keyboard.press("Tab");
  await page.keyboard.type("ana");
  await page.keyboard.press("Tab");
  await page.keyboard.type("a wrong password");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("alert")).toHaveText(texts.errorWrongSignIn);

  await page.getByLabel(texts.passwordLabel, { exact: true }).focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(server.owner.password);
  await page.keyboard.press("Enter");
  await expect(page.getByText(texts.homeFine)).toBeVisible();
});

test("a member chooses their own password first", async ({ page, server, texts }) => {
  await server.claim(page);
  const [first, own] = [randomBytes(8).toString("hex"), randomBytes(8).toString("hex")];
  const member = await page.request.post("/api/v1/accounts", {
    data: { name: "Ion", password: first },
  });
  expect(member.ok()).toBe(true);
  await page.request.delete("/api/v1/session");

  await page.goto("/");
  await page.getByLabel(texts.nameLabel).fill("Ion");
  await page.getByLabel(texts.passwordLabel, { exact: true }).fill(first);
  await page.getByRole("button", { name: texts.signInButton }).click();
  await expect(page.getByRole("heading", { name: texts.firstPasswordTitle })).toBeVisible();
  await check(page);
  await page.getByLabel(texts.oldPasswordLabel).fill(first);
  await page.getByLabel(texts.newPasswordLabel).fill("too short");
  await page.getByRole("button", { name: texts.passwordSave }).click();
  await expect(page.getByLabel(texts.newPasswordLabel)).toHaveAccessibleDescription(
    texts.errorPasswordTooShort,
  );
  await page.getByLabel(texts.newPasswordLabel).fill(own);
  await page.getByRole("button", { name: texts.passwordSave }).click();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(numbers(page, texts)).toBeHidden(); // only for admins
});

test("the server goes away and comes back", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(numbers(page, texts)).toBeVisible();
  await server.switchOff();
  await expect(page.getByText(texts.homeOffline)).toBeVisible({
    timeout: 10_000,
  });
  await expect(numbers(page, texts)).toBeVisible(); // the last known numbers
  await check(page);
  await server.switchOn();
  await expect(page.getByText(texts.homeFine)).toBeVisible({
    timeout: 15_000,
  });
});

test("damaged admin passwords", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.damageAdmins();
  await page.context().clearCookies();
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.damagedTitle })).toBeVisible();
  await expect(page.getByLabel(texts.nameLabel)).toBeVisible(); // members can still sign in
  await check(page);
});

test("signing out in one tab signs out all of them", async ({ page, context, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  const other = await context.newPage();
  await other.goto("/");
  await expect(other.getByText(texts.homeFine)).toBeVisible();
  await signOut(page, texts);
  await expect(other.getByRole("heading", { name: texts.signInTitle })).toBeVisible({
    timeout: 10_000,
  });
});

async function sendPassword(page: Page, texts: Texts, person: { name: string; password: string }) {
  await page.getByLabel(texts.nameLabel).fill(person.name);
  await page.getByLabel(texts.passwordLabel, { exact: true }).fill(person.password);
  await page.getByRole("button", { name: texts.signInButton }).click();
}

async function signIn(page: Page, texts: Texts, person: { name: string; password: string }) {
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible({
    timeout: 25_000,
  });
  await sendPassword(page, texts, person);
  await expect(page.getByText(texts.homeFine)).toBeVisible();
}

/** Ion is a member, and only admins may see how busy the server is. */
async function seesNoNumbers(page: Page, texts: Texts) {
  await expect(numbers(page, texts)).toHaveCount(0);
  await page.waitForTimeout(3000); // longer than the server needs for the next ones
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(numbers(page, texts)).toHaveCount(0);
}

test("the next person sees nothing of the one before", async ({ page, context, server, texts }) => {
  test.setTimeout(90_000);
  await server.claim(page);
  await server.addMember();
  const other = await context.newPage();
  for (const tab of [page, other]) {
    await tab.goto("/");
    await expect(numbers(tab, texts)).toBeVisible();
  }

  await test.step("after the session ended somewhere else", async () => {
    await server.endBrowsers();
    await signIn(page, texts, server.member);
    await seesNoNumbers(page, texts);
  });
  await test.step("after signing out in another tab", async () => {
    await signOut(page, texts);
    await signIn(page, texts, server.owner);
    await other.reload();
    await expect(numbers(other, texts)).toBeVisible();
    await signOut(other, texts);
    await signIn(page, texts, server.member);
    await seesNoNumbers(page, texts);
  });
  await test.step("on a sign-in page from before", async () => {
    await signOut(page, texts);
    await other.reload();
    await expect(other.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
    await signIn(page, texts, server.owner);
    await expect(numbers(page, texts)).toBeVisible();
    await signIn(other, texts, server.member);
    await seesNoNumbers(other, texts);
    await seesNoNumbers(page, texts); // the open page of the admin changes too
  });
});

test("signing out of a session that has ended already", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/account");
  await expect(page.getByText(texts.deviceThis, { exact: true })).toBeVisible();
  await server.endBrowsers();
  await signOut(page, texts);
  // At once, and not when the live connection notices it.
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
});

test("every page says whether the server is there", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/settings");
  const status = page.getByRole("status").filter({ visible: true });
  const version = page.getByRole("button", { name: texts.settingsAboutTitle });
  await expect(status.getByText(texts.serverOnline)).toBeVisible();
  await expect(version).toHaveText(/^v\d+\.\d+/);
  const known = await version.innerText();
  await check(page);

  await server.switchOff();
  await expect(status.getByText(texts.serverOffline)).toBeVisible({ timeout: 15_000 });
  await expect(version).toHaveText(known);
  await check(page);
  await server.switchOn();
  await expect(status.getByText(texts.serverOnline)).toBeVisible({ timeout: 15_000 });
});

test("the version tells about the server, also a member with the keyboard", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await server.addMember();
  await page.request.delete("/api/v1/session");
  await page.goto("/");
  await signIn(page, texts, server.member);
  await page.goto("/settings");
  const version = page.getByRole("button", { name: texts.settingsAboutTitle });
  await version.focus();
  await page.keyboard.press("Enter");
  const about = page.getByRole("dialog", { name: texts.settingsAboutTitle });
  await expect(about.getByText("acasa-home")).toBeVisible();
  await expect(about.getByText(/^acasa \d/)).toBeVisible();
  await expect(about.getByText(texts.specsOs)).toBeVisible();
  await expect(about.getByText(texts.specsUptime)).toBeVisible();
  await check(page);
  await page.keyboard.press("Escape");
  await expect(about).toBeHidden();
  await expect(version).toBeFocused();
});

test("the state of the server stays visible in a low window", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.setViewportSize({ width: 1280, height: 420 });
  await page.goto("/");
  await expect(page.getByText(texts.serverOnline)).toBeInViewport({ ratio: 1 });
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(page.getByText(texts.serverOnline)).toBeInViewport({ ratio: 1 });
});

test("an app icon opens the page of the app, and from there the app", async ({
  page,
  server,
  texts,
}) => {
  const app = await program("the photos");
  await server.claim(page);
  const port = await server.addApp("photos", app.port);
  const other = await program("another program");
  await server.addApp("notes", 9, other.port);

  await page.goto("/");
  await page.getByRole("link", { name: /^notes/ }).click();
  await expect(page.getByRole("button", { name: texts.widgetAppsOpen })).toBeDisabled();
  await expect(page.getByText(texts.widgetAppsNoPort)).toBeVisible();
  await check(page);

  await page.goto("/");
  await page.getByRole("link", { name: "photos" }).click();
  await expect(page).toHaveURL(/\/apps\/photos$/);
  await expect(page.getByRole("heading", { name: "photos" })).toBeVisible();
  await check(page);
  await page.getByRole("link", { name: texts.widgetAppsOpen, exact: true }).click();
  await expect(page.getByText("the photos")).toBeVisible();
  expect(new URL(page.url()).port).toBe(String(port));
  app.server.close();
  other.server.close();
});

test("signing out without the server says that it didn't work", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(numbers(page, texts)).toBeVisible();
  await page.getByRole("link", { name: texts.navAccount }).click();
  await expect(page.getByText(texts.deviceThis, { exact: true })).toBeVisible();
  await server.switchOff();
  await signOut(page, texts);
  await expect(page.getByRole("alert")).toHaveText(texts.errorOffline);
  await check(page);
});

test("ten tabs work at once", async ({ page, context, server, texts }) => {
  await server.claim(page);
  for (let i = 0; i < 10; i++) {
    const tab = await context.newPage();
    await tab.goto("/");
    await expect(numbers(tab, texts)).toBeVisible();
  }
});

/** A small web server in place of a program. It remembers the cookies that it received. */
async function program(text: string) {
  const cookies: (string | undefined)[] = [];
  const server = createServer((request, answer) => {
    cookies.push(request.headers.cookie);
    answer.setHeader("Content-Type", "text/html");
    answer.end(text);
  });
  await new Promise<void>((done) => {
    server.listen(0, "127.0.0.1", done);
  });
  const address = server.address();
  if (typeof address !== "object" || !address) throw new Error("no free port");
  return { server, cookies, port: address.port };
}

test("signing in leads on to the app that somebody wanted", async ({ page, server, texts }) => {
  const app = await program("the photos");
  await server.claim(page);
  const port = await server.addApp("photos", app.port);
  await page.request.delete("/api/v1/session");

  await page.goto(`http://127.0.0.1:${port}/`);
  expect(page.url()).toBe(`${server.url}/?app=photos`);
  await sendPassword(page, texts, server.owner);
  await expect(page.getByText("the photos")).toBeVisible();
  expect(new URL(page.url()).port).toBe(String(port));
  expect(app.cookies.join()).not.toContain("acasa_session");
  app.server.close();
});

test("signing in never leads to another program", async ({ page, server, texts }) => {
  const other = await program("another program");
  await server.claim(page);
  // It has the port that belongs to the app.
  await server.addApp("photos", 9, other.port);
  await page.request.delete("/api/v1/session");

  await page.goto("/?app=photos");
  const asked = page.waitForResponse("**/api/v1/apps");
  await signIn(page, texts, server.owner);
  expect(await (await asked).json()).toEqual([
    { id: "photos", port: other.port, state: "no_port" },
  ]);
  // Going on would have happened by now.
  await page.waitForTimeout(500);
  expect(new URL(page.url()).origin).toBe(server.url);
  expect(other.cookies).toEqual([]);
  other.server.close();
});

/** Ana is signed in. visitApp opens an app in another tab, whose page adds Ion's session in every way that a script can. */
async function badApp(page: Page, server: Server, texts: Texts) {
  // With a name, because an address has no cookies for a whole domain. Go doesn't like
  // the "_", but browsers accept it.
  const host = "my_server.localhost";
  const home = server.url.replace("127.0.0.1", host);
  await server.claim(page);
  await server.addMember();
  const ion = await server.tokenOf(server.member);
  const added = [
    "acasa_session=acasa_nobody; path=/api/v1",
    `acasa_session=${ion}; path=/api`,
    `acasa_session=${ion}; path=/api/v1/session`,
    `acasa_session=${ion}; path=/; domain=${host}`,
    `=acasa_session=${ion}; path=/`,
  ];
  const app = await program(
    `the photos<script>for (const c of ${JSON.stringify(added)}) document.cookie = c</script>`,
  );
  const port = await server.addApp("photos", app.port);
  await page.goto(home);
  await signIn(page, texts, server.owner);
  const visitApp = async () => {
    const other = await page.context().newPage();
    await other.goto(`http://${host}:${port}/`);
    await expect(other.getByText("the photos")).toBeVisible();
    app.server.close();
  };
  return { home, visitApp };
}

test("an app can't put somebody into another account", async ({ page, server, texts }) => {
  const { home, visitApp } = await badApp(page, server, texts);
  await visitApp();
  // The first answer refuses to guess, and takes the added ones away.
  const refused = page.waitForResponse("**/api/v1/session");
  await page.goto(home);
  expect((await refused).status()).toBe(401);
  const right = page.waitForResponse("**/api/v1/session");
  await page.reload();
  expect(await (await right).json()).toMatchObject({ name: "Ana" });
  await expect(page.getByText(texts.homeFine)).toBeVisible();
});

test("signing out holds, whatever an app added", async ({ page, server, texts }) => {
  const { visitApp } = await badApp(page, server, texts);
  await page.getByRole("link", { name: texts.navAccount }).click();
  await expect(page.getByText(texts.deviceThis, { exact: true })).toBeVisible();
  await visitApp();
  await signOut(page, texts);
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
  await page.reload();
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
});

test("a click at the edge of a button counts, although it shrinks", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/apps");
  const chip = page.getByRole("button", { name: texts.storeCategoryMedia, exact: true });
  await expect(chip).toHaveAttribute("aria-pressed", "false");
  await expect(page.getByRole("listitem").first()).toBeVisible();
  const settled = () =>
    page.evaluate(() => Promise.allSettled(document.getAnimations().map((a) => a.finished)));
  await settled();
  const box = await chip.boundingBox();
  if (!box) throw new Error("the button is not there");
  await page.mouse.move(box.x + 1, box.y + box.height / 2);
  await page.mouse.down();
  // The finger is beside the smaller button now.
  await expect.poll(async () => (await chip.boundingBox())?.x ?? 0).toBeGreaterThan(box.x + 1);
  await page.mouse.up();
  await expect(chip).toHaveAttribute("aria-pressed", "true");
});
