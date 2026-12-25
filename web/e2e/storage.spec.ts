import type { Page } from "@playwright/test";

import { check, expect, test, type Texts } from "./server";

const row = (page: Page, name: string) => page.getByRole("listitem").filter({ hasText: name });
const heading = (page: Page, texts: Texts) => page.getByRole("heading", { name: texts.navStorage });

// acasad runs with --fake, so these are its example disks.
test("an admin sees what each disk is used for", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await page.getByRole("link", { name: texts.navStorage }).click();
  await expect(heading(page, texts)).toBeFocused();
  await expect(page.getByRole("listitem")).toHaveCount(7);
  await expect(row(page, "Samsung SSD 980 PRO")).toContainText(texts.diskSystem);
  await expect(row(page, "EXAMPLE2")).toContainText(texts.diskPool.replace("{system}", "ZFS"));
  await expect(row(page, "EXAMPLE4").getByText(texts.diskInUse, { exact: true })).toBeVisible();
  await expect(row(page, "EXAMPLE5")).toContainText(texts.diskUnclear);
  await expect(row(page, "Elements 2621")).toContainText(texts.diskData);
  await expect(row(page, "Elements 2621")).toContainText("Fotografii vechi");
  await expect(row(page, "EXAMPLE7")).toContainText(texts.diskNothing);
  await check(page);
});

test("a member can't open the storage", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.addMember();
  await page.request.post("/api/v1/session", { data: server.member });
  expect((await page.request.get("/api/v1/disks")).status()).toBe(403);
  await page.goto("/storage");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await expect(page.getByRole("link", { name: texts.navStorage })).toBeHidden();
});

test("the storage page while it waits, without disks, and when it fails", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  const { promise: asked, resolve: answer } = Promise.withResolvers<void>();
  let reply: { status: number; json: object } = { status: 500, json: { code: "internal_error" } };
  await page.route("**/api/v1/disks", async (route) => {
    await asked;
    await route.fulfill(reply);
  });
  await page.goto("/storage");
  await expect(page.getByRole("status", { name: texts.storageLoading })).toBeVisible();
  await check(page);

  answer();
  await expect(page.getByText(texts.storageProblem)).toBeVisible();
  await check(page);

  reply = { status: 200, json: { disks: [] } };
  await page.getByRole("button", { name: texts.tryAgain }).click();
  await expect(page.getByText(texts.storageNone)).toBeVisible();
  await expect(page.getByText(texts.storageProblem)).toBeHidden();
  await check(page);

  // A newer server says something that this page doesn't know yet, and very little else.
  const disk = { name: "sdz", size_bytes: 0, read_only: true, unclear: false, contents: [] };
  reply = {
    status: 200,
    json: {
      disks: [
        { ...disk, use: "new" },
        { ...disk, name: "sdy", use: "pool", pool: "new" },
      ],
    },
  };
  await page.reload();
  await expect(row(page, "sdz")).toContainText(texts.diskNoModel);
  await expect(row(page, "sdz")).toContainText(texts.diskInUse);
  await expect(row(page, "sdz")).toContainText(texts.diskReadOnly);
  await expect(row(page, "sdy")).toContainText(texts.diskPool.replace("{system}", "new"));
  await check(page);
});

test("the storage page without the server", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/storage");
  await expect(page.getByRole("listitem")).toHaveCount(7);
  await server.switchOff();
  const old = page.getByText(texts.lastKnown.split("{")[0] ?? "");
  await expect(old).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("listitem")).toHaveCount(7); // the last known disks
  await check(page);

  await page.getByRole("link", { name: texts.navHome }).click();
  await page.getByRole("link", { name: texts.navStorage }).click();
  await expect(page.getByRole("alert")).toHaveText(texts.errorOffline);
  await expect(page.getByRole("listitem")).toHaveCount(7);
  await check(page);

  await server.switchOn();
  await expect(old).toBeHidden({ timeout: 15_000 });
  await expect(page.getByRole("alert")).toBeHidden();
});

// The bar at the bottom of a phone is fixed, so nobody could scroll to what is
// beside the window. 320 is also a laptop at 400%.
test("every page can be reached on a narrow phone", async ({ page, server, texts, locale }) => {
  await server.claim(page);
  await page.setViewportSize({ width: 320, height: 640 });
  await page.goto("/");
  const links = page.getByRole("navigation", { name: texts.navLabel }).getByRole("link");
  await expect(links).toHaveCount(4);
  const outside = () =>
    links.evaluateAll((all) =>
      all.flatMap((link) => {
        const text = document.createRange();
        text.selectNodeContents(link);
        return [link, text]
          .map((part) => part.getBoundingClientRect())
          .filter(({ left, right }) => left < 0 || right > innerWidth)
          .map(({ left, right }) => `${link.textContent}: ${left} to ${right}`);
      }),
    );
  expect(await outside()).toEqual([]);

  // One more must fit too: the page about updates is on its way.
  await links.last().evaluate(
    (link, text) => {
      const more = link.cloneNode();
      more.textContent = text;
      link.before(more);
    },
    locale === "ro-RO" ? "Actualizări" : "Updates",
  );
  await expect(links).toHaveCount(5);
  expect(await outside()).toEqual([]);
  // In one row: a second one would cover more of the page.
  const tops = await links.evaluateAll((all) =>
    all.map((link) => link.getBoundingClientRect().top),
  );
  expect(new Set(tops).size).toBe(1);
});
