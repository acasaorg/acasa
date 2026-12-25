import type { Page } from "@playwright/test";

import type { Activity, ActivityEntry } from "../src/api";
import { check, expect, test, type Texts } from "./server";

const heading = (page: Page, texts: Texts) =>
  page.getByRole("heading", { level: 1, name: texts.navActivity });
const rows = (page: Page) => page.getByRole("main").getByRole("listitem");
const row = (page: Page, text: string) => rows(page).filter({ hasText: text });

const entry = (id: string, action: string, result: string, more = {}): ActivityEntry => ({
  id,
  at: "2026-12-24T10:00:00.000Z",
  change: { action, result, version: "9.0.0", ...more },
});

/** Answers instead of the server. */
const pretend = (page: Page, answer: (before: string | null) => Partial<Activity>) =>
  page.route("**/api/v1/activity*", (route) =>
    route.fulfill({
      json: { entries: [], ...answer(new URL(route.request().url()).searchParams.get("before")) },
    }),
  );

test("an admin sees what happened, and hears about it at once", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await page.getByRole("link", { name: texts.activityLink }).click();
  await expect(heading(page, texts)).toBeFocused();
  await expect(rows(page)).toHaveCount(1);
  await expect(row(page, texts.activitySetup)).toContainText(texts.activityBySetupCode);
  await check(page);

  // Ana chooses a new password in another tab.
  const answer = await page.request.post("/api/v1/password/change", {
    data: { old_password: server.owner.password, new_password: server.member.password },
  });
  expect(answer.ok()).toBe(true);
  const changed = row(page, texts.activityAdminPhrase.replace("{name}", server.owner.name));
  await expect(changed).toContainText(texts.activityBy.replace("{name}", server.owner.name));
  await expect(changed).not.toContainText(texts.activityStarted);
  await expect(rows(page)).toHaveCount(2);
  await page.reload();
  await expect(rows(page)).toHaveCount(2);
});

test("a member can't see the activity", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.addMember();
  await page.request.post("/api/v1/session", { data: server.member });
  expect((await page.request.get("/api/v1/activity")).status()).toBe(403);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  await expect(page.getByRole("link", { name: texts.activityLink })).toBeHidden();
  await page.goto("/activity");
  await expect(heading(page, texts)).toBeHidden();
  await expect(page.getByRole("link", { name: texts.navHome })).toBeVisible();
});

test("entries of a newer version, and hostile ones", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.setViewportSize({ width: 320, height: 640 });
  const attack = `<img src=x onerror="document.title='broken'">`;
  await pretend(page, () => ({
    damaged_lines: 2,
    entries: [
      entry("change-9", "rotate-keys", "postponed", { details: { secret: "not shown" } }),
      entry("change-8", attack, "done", { details: { account: attack } }),
      { ...entry("change-7", "w".repeat(5000), "new\u202E\n".repeat(999)), by: "x".repeat(5000) },
      entry("change-6", "update-acasa", "failed", {
        details: { from: "1.0.0", to: "1.1.0", reason: "it hangs" },
      }),
      entry("change-5", "add-admin", "locked", {
        details: { account: "A".repeat(26), "claimed-admin": "B".repeat(26) },
      }),
      entry("change-4", "start", "damaged"),
      entry("change-3", "approve-update", "refused", {
        details: { version: "1.2.0", "claimed-admin": "B".repeat(26), more: "in English" },
      }),
      entry("change-2", "approve-update", "refused", { details: { problem: "in English" } }),
      entry("change-1", "start-update", "done", { details: { version: "1.3.0" } }),
      { id: "photo-1", at: "2026-12-23T10:00:00.000Z" },
    ],
  }));
  await page.goto("/activity");
  await expect(rows(page)).toHaveCount(10);
  await expect(row(page, "rotate-keys")).toContainText("postponed");
  await expect(row(page, attack)).toBeVisible();
  await expect(row(page, "wwww")).not.toContainText("w".repeat(81));
  await expect(row(page, "wwww")).not.toContainText("\u202E");
  await expect(row(page, "1.1.0")).toContainText(
    texts.activityUpdateFailed.replace("{from}", "1.0.0"),
  );
  await expect(row(page, texts.activityLocked)).toContainText(
    texts.activityWrongFor.replace("{name}", texts.activityNobody),
  );
  await expect(row(page, texts.activityStartDamaged)).toBeVisible();
  await expect(row(page, "photo-1")).toBeVisible();
  const approval = row(page, texts.activityUpdateApproved.replace("{version}", "1.2.0"));
  await expect(approval).toContainText(texts.activityMore);
  await expect(page.getByText(texts.activityMore)).toHaveCount(1);
  await expect(row(page, texts.activityUpdateList)).toContainText(texts.activityRefused);
  await expect(row(page, texts.activityUpdateStart.replace("{version}", "1.3.0"))).toBeVisible();
  await expect(page.getByText("in English")).toBeHidden();
  await expect(page.getByText("not shown")).toBeHidden();
  await expect(page).not.toHaveTitle("broken");
  await check(page);
});

test("a very long timeline", async ({ page, server, texts }) => {
  await server.claim(page);
  let isBroken = true;
  await page.route("**/api/v1/activity*", async (route) => {
    const from = Number(new URL(route.request().url()).searchParams.get("before") ?? 1000);
    if (from < 1000 && isBroken) {
      await route.fulfill({ status: 503, json: { code: "host_unavailable" } });
      return;
    }
    const entries = Array.from({ length: 50 }, (_, i) => entry(`change-${from - i}`, "x", "done"));
    // The start of the change that the page before ended with.
    if (from < 1000) entries.unshift(entry("change-951", "x", "started"));
    await route.fulfill({ json: { entries, ...(from > 900 && { older: `${from - 50}` }) } });
  });
  await page.goto("/activity");
  await expect(rows(page)).toHaveCount(50);
  await page.getByRole("button", { name: texts.activityOlder }).click();
  await expect(page.getByText(texts.errorHostUnavailable)).toBeVisible();
  await expect(rows(page)).toHaveCount(50);
  await check(page);
  isBroken = false;
  await page.getByRole("button", { name: texts.tryAgain }).click();
  await expect(rows(page)).toHaveCount(100);
  await expect(page.getByText(texts.activityStarted)).toBeHidden();
  await page.getByRole("button", { name: texts.activityOlder }).click();
  await expect(rows(page)).toHaveCount(150);
  await expect(page.getByRole("button", { name: texts.activityOlder })).toBeHidden();
});

test("the activity page while it waits, when it fails, and when it is empty", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  const { promise: asked, resolve: answer } = Promise.withResolvers<void>();
  let reply: { status: number; json: object } = { status: 500, json: { code: "internal_error" } };
  await page.route("**/api/v1/activity*", async (route) => {
    await asked;
    await route.fulfill(reply);
  });
  await page.goto("/activity");
  await expect(page.getByRole("status", { name: texts.activityLoading })).toBeVisible();
  await check(page);
  answer();
  await expect(page.getByRole("alert")).toHaveText(texts.errorGeneral);
  await check(page);
  reply = { status: 200, json: { entries: [], host_unavailable: true } };
  await page.getByRole("button", { name: texts.tryAgain }).click();
  await expect(page.getByText(texts.activityIncomplete)).toBeVisible();
  await expect(page.getByText(texts.activityNone)).toBeHidden();
  await check(page);
  reply = { status: 200, json: { entries: [] } };
  await page.reload();
  await expect(page.getByText(texts.activityNone)).toBeVisible();
  await check(page);
});

test("the activity page without the server", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/activity");
  await expect(rows(page)).toHaveCount(1);
  await server.switchOff();
  const old = page.getByText(texts.lastKnown.split("{")[0] ?? "");
  await expect(old).toBeVisible({ timeout: 10_000 });
  await expect(rows(page)).toHaveCount(1);
  await check(page);
  await server.switchOn();
  await expect(old).toBeHidden({ timeout: 15_000 });
  await expect(rows(page)).toHaveCount(1);
});
