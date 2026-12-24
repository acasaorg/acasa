import { randomBytes } from "node:crypto";

import { check, expect, test } from "./server";

test("an admin adds, renames, helps and removes somebody", async ({
  page,
  browser,
  server,
  texts,
}) => {
  await server.claim(page);
  await page.goto("/");
  await page.getByRole("link", { name: texts.navPeople }).click();
  await expect(page.getByRole("heading", { name: texts.navPeople })).toBeVisible();
  await check(page);

  await page.getByRole("button", { name: texts.addPerson }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel(texts.nameLabel).fill(server.owner.name);
  await dialog.getByRole("button", { name: texts.add }).click();
  await expect(dialog.getByText(texts.errorNameTaken)).toBeVisible();
  await check(page);
  await dialog.getByLabel(texts.nameLabel).fill("Ion");
  await dialog.getByLabel(texts.nameLabel).press("Enter");
  await expect(dialog.getByText(texts.passwordGiveText)).toBeVisible();
  const first = await dialog.locator("code").innerText();
  await check(page);
  // It is shown only once, so nothing closes it by accident.
  await page.mouse.click(5, 5);
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByPlaceholder(texts.findPlaceholder)).toBeHidden();
  await dialog.getByRole("button", { name: texts.done }).click();

  // Ion signs in with it, somewhere else, and gets a password of their own.
  const elsewhere = await browser.newContext({ baseURL: server.url });
  const own = randomBytes(12).toString("hex");
  const signIn = (password: string) =>
    elsewhere.request.post("/api/v1/session", { data: { name: "Ion", password } });
  expect((await signIn(first)).ok()).toBe(true);
  const changed = await elsewhere.request.post("/api/v1/password/change", {
    data: { old_password: first, new_password: own },
  });
  expect(changed.ok()).toBe(true);

  const ion = page.getByRole("listitem").filter({ hasText: "Ion" });
  await ion.getByRole("button", { name: texts.resetPerson }).click();
  await dialog.getByRole("button", { name: texts.resetPersonButton }).click();
  await expect(dialog.locator("code")).not.toHaveText(first);
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  expect((await elsewhere.request.get("/api/v1/session")).status()).toBe(401);
  await elsewhere.close();

  await ion.getByRole("button", { name: texts.rename }).click();
  await dialog.getByLabel(texts.nameLabel).fill("Ionel");
  await dialog.getByRole("button", { name: texts.save }).click();
  await expect(dialog).toBeHidden();
  const ionel = page.getByRole("listitem").filter({ hasText: "Ionel" });
  await ionel.getByRole("button", { name: texts.remove }).click();
  await check(page);
  await dialog.getByRole("button", { name: texts.remove }).click();
  await expect(ionel).toBeHidden();
  await expect(page.getByRole("heading", { name: texts.navPeople })).toBeFocused();
});

test("an open page follows what happens elsewhere", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/people");
  await expect(page.getByText(server.owner.name).first()).toBeVisible();
  const added = await page.request.post("/api/v1/accounts", {
    data: { name: "Ion", password: randomBytes(12).toString("hex") },
  });
  expect(added.ok()).toBe(true);
  await expect(page.getByText("Ion", { exact: true })).toBeVisible();
  const { id } = await added.json();
  expect((await page.request.delete(`/api/v1/accounts/${id}`)).ok()).toBe(true);
  await expect(page.getByText("Ion", { exact: true })).toBeHidden();
  await expect(page.getByRole("heading", { name: texts.navPeople })).toBeVisible();
});

test("the page of a removed person closes at once", async ({
  page,
  browser,
  server,
  texts,
  locale,
}) => {
  await server.claim(page);
  const [first, own] = [randomBytes(12).toString("hex"), randomBytes(12).toString("hex")];
  const added = await page.request.post("/api/v1/accounts", {
    data: { name: "Ion", password: first },
  });
  const { id } = await added.json();
  const elsewhere = await browser.newContext({ baseURL: server.url, locale });
  const theirs = await elsewhere.newPage();
  await elsewhere.request.post("/api/v1/session", { data: { name: "Ion", password: first } });
  const changed = await elsewhere.request.post("/api/v1/password/change", {
    data: { old_password: first, new_password: own },
  });
  expect(changed.ok()).toBe(true);
  await theirs.goto("/account");
  await expect(theirs.getByRole("heading", { level: 1 })).toBeVisible();
  expect((await page.request.delete(`/api/v1/accounts/${id}`)).ok()).toBe(true);
  // Without the event, it would take up to 15 seconds.
  await expect(theirs.getByRole("button", { name: texts.signInButton, exact: true })).toBeVisible();
  await elsewhere.close();
});

test("the keyboard and the title follow to the next page", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(page).toHaveTitle(`${texts.navHome} · acasa`);
  await page.getByRole("link", { name: texts.navPeople }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: texts.navPeople })).toBeFocused();
  await expect(page).toHaveTitle(`${texts.navPeople} · acasa`);
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByPlaceholder(texts.findPlaceholder)).toBeFocused();
  await page.keyboard.type(texts.navAccount);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: texts.navAccount })).toBeFocused();
});

// Every build gives its files new names, and the old ones are gone.
test("acasa was updated while a page was open", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.context().clearCookies();
  await page.goto("/");
  let isGone = true;
  await page.route("**/assets/signed-in-*.js", (route) =>
    isGone ? route.fulfill({ status: 404 }) : route.continue(),
  );
  page.once("load", () => (isGone = false)); // the new page knows the new names
  await page.getByLabel(texts.nameLabel).fill(server.owner.name);
  await page.getByLabel(texts.passwordLabel, { exact: true }).fill(server.owner.password);
  await page.getByRole("button", { name: texts.signInButton }).click();
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();

  isGone = true; // and loading again doesn't help
  await page.reload();
  await expect(page.getByRole("heading", { name: texts.brokenTitle })).toBeVisible();
  await check(page);
  isGone = false;
  await page.getByRole("button", { name: texts.loadAgain }).click();
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
});

test("without any texts, the page still says something", async ({ page, server }) => {
  await page.route(/\/assets\/(en|ro)-.*\.js/, (route) => route.fulfill({ status: 404 }));
  await page.goto(server.url);
  await expect(page.getByRole("heading", { name: "This page stopped working." })).toBeVisible();
});

test("a member can't open the people", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.addMember();
  await page.request.post("/api/v1/session", { data: server.member });
  await page.goto("/people");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await expect(page.getByRole("link", { name: texts.navAccount })).toBeVisible();
  await expect(page.getByRole("link", { name: texts.navPeople })).toBeHidden();
});

test("one's own account: devices, password, colours and language", async ({
  page,
  browser,
  server,
  texts,
}) => {
  await server.claim(page);
  const elsewhere = await browser.newContext({ baseURL: server.url, userAgent: "curl/8" });
  await elsewhere.request.post("/api/v1/session", { data: server.owner });
  await page.goto("/account");
  const other = page.getByRole("listitem").filter({ hasText: texts.deviceUnknown });
  await expect(other).toBeVisible();
  await expect(page.getByText(texts.deviceThis, { exact: true })).toBeVisible();
  await check(page);
  await other.getByRole("button", { name: texts.signOut }).click();
  await expect(other).toBeHidden();
  expect((await elsewhere.request.get("/api/v1/session")).status()).toBe(401);
  await elsewhere.close();

  const next = randomBytes(12).toString("hex");
  const save = page.getByRole("button", { name: texts.passwordSave });
  await page.getByLabel(texts.passwordCurrentLabel).fill("not the right one");
  await page.getByLabel(texts.newPasswordLabel).fill(next);
  await save.click();
  await expect(page.getByText(texts.errorWrongSignIn)).toBeVisible();
  await page.getByLabel(texts.passwordCurrentLabel).fill(server.owner.password);
  await save.click();
  await expect(page.getByText(texts.passwordChanged)).toBeVisible();
  await expect(page.getByLabel(texts.passwordCurrentLabel)).toHaveValue("");

  await page.getByLabel(texts.themeLabel).selectOption("dark");
  await expect(page.locator("html")).toHaveCSS("color-scheme", "dark");
  await check(page);
  await page.getByLabel(texts.themeLabel).selectOption("light");
  await expect(page.locator("html")).toHaveCSS("color-scheme", "light");
  await check(page);
  const language = page.locator("select").last();
  await language.selectOption("ro");
  await expect(page.getByRole("heading", { name: "Contul meu" })).toBeVisible();
  await language.selectOption("en");
  await page.reload();
  await expect(page.getByRole("heading", { name: "My account" })).toBeVisible();
});

test("typing right after opening the search loses nothing", async ({ page, server, texts }) => {
  await server.claim(page);
  const code = page.waitForResponse(/\/find-[^/]*\.js$/);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await (await code).finished();
  await page.waitForTimeout(200); // until the browser has read the code
  await page.keyboard.press("Control+k");
  await page.keyboard.type("people");
  await expect(page.getByPlaceholder(texts.findPlaceholder)).toHaveValue("people");

  // The keyboard goes back to where it was.
  await page.keyboard.press("Escape");
  const link = page.getByRole("link", { name: texts.navPeople });
  await link.focus();
  await page.keyboard.press("Control+k");
  await expect(page.getByPlaceholder(texts.findPlaceholder)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(link).toBeFocused();
});

test("a page that opens late doesn't take the search away", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await page.route(/\/people-[^/]*\.js$/, async (route) => {
    await new Promise((later) => setTimeout(later, 1000));
    await route.continue();
  });
  await page.getByRole("link", { name: texts.navPeople }).click();
  await page.keyboard.press("Control+k");
  const field = page.getByPlaceholder(texts.findPlaceholder);
  await expect(field).toBeFocused();
  await expect(page.locator("h1", { hasText: texts.navPeople })).toBeAttached();
  await page.waitForTimeout(200);
  await expect(field).toBeFocused();
});

test("finding with the keyboard only", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await page.keyboard.press("Control+k");
  const field = page.getByPlaceholder(texts.findPlaceholder);
  await expect(field).toBeFocused();
  await check(page);
  await page.keyboard.type("zzz");
  await expect(page.getByText(texts.findNothing)).toBeVisible();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(texts.navPeople.slice(0, 4).toLowerCase());
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/people$/);
  await expect(field).toBeHidden();

  await page.keyboard.press("Control+k");
  await expect(field).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(field).toBeHidden();
  await page.keyboard.press("Control+K"); // with Caps Lock
  await expect(field).toBeFocused();
  await page.keyboard.type(texts.signOut);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: texts.signInTitle })).toBeVisible();
});
