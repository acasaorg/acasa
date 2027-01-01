// A website with releases for each test, and a server that looks there. Nothing
// is replaced: the test does what acasa-updater would do.
import { execFile } from "node:child_process";
import { randomBytes } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdir, mkdtemp, rm, stat, writeFile } from "node:fs/promises";
import { createServer, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

import type { Page } from "@playwright/test";

import type { Updates } from "../src/api";
import { check, expect, type Server, test as base, testPrograms, type Texts } from "./server";

const run = promisify(execFile);
const [OLD, NEW] = ["v98.0.0", "v98.1.0"];
const NEWS = "Faster photos.\n<b>Not bold</b>";
const SIZE = 3_000_000;
const processor = process.arch === "x64" ? "amd64" : process.arch;

class Site {
  readonly folder: string;
  isDown = false;
  /** Sends only half of an archive, and then nothing until it is false again. */
  isSlow = false;
  private waiting: ServerResponse[] = [];
  private readonly server = createServer((request, answer) => {
    void this.send(request.url ?? "/", request.headers.range, answer);
  });

  constructor(folder: string) {
    this.folder = folder;
  }

  async listen(): Promise<string> {
    await new Promise<void>((done) => {
      this.server.listen(0, "127.0.0.1", done);
    });
    // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- it listens on a port
    return `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  private async send(url: string, range: string | undefined, answer: ServerResponse) {
    const file = join(this.folder, url);
    const size = this.isDown
      ? undefined
      : await stat(file).then(
          (s) => s.size,
          () => undefined,
        );
    if (size === undefined) {
      answer.writeHead(404).end();
      return;
    }
    const start = Number(/^bytes=(\d+)-/.exec(range ?? "")?.[1] ?? 0);
    const isHalf = this.isSlow && url.endsWith(".tar.gz");
    answer.writeHead(range ? 206 : 200, {
      "Content-Length": size - start,
      ...(range && { "Content-Range": `bytes ${start}-${size - 1}/${size}` }),
    });
    if (isHalf && start >= size / 2) {
      this.waiting.push(answer);
      return;
    }
    const end = isHalf ? size / 2 - 1 : size - 1;
    createReadStream(file, { start, end }).pipe(answer, { end: !isHalf });
    if (isHalf) this.waiting.push(answer);
  }

  /** The slow connection breaks, and the next one is fast. */
  speedUp() {
    this.isSlow = false;
    for (const answer of this.waiting) answer.destroy();
    this.waiting = [];
  }

  async close() {
    this.speedUp();
    this.server.closeAllConnections();
    await new Promise((done) => {
      this.server.close(done);
    });
  }
}

const test = base.extend<{ site: Site }>({
  // oxlint-disable-next-line no-empty-pattern -- Playwright wants a pattern here
  site: async ({}, use) => {
    const folder = await mkdtemp(join(tmpdir(), "acasa-site-"));
    const archive = join(folder, `acasa-${NEW}-linux-${processor}.tar.gz`);
    await writeFile(archive, randomBytes(SIZE));
    const site = new Site(folder);
    await run(join(testPrograms, "testsite"), [
      "-folder",
      folder,
      "-version",
      NEW,
      "-news",
      NEWS,
      archive,
    ]);
    await use(site);
    await site.close();
    await rm(folder, { recursive: true });
  },
  releases: async ({ site }, use) => use(await site.listen()),
});

/** What acasa-updater leaves behind. */
async function ends(server: Server, worked: boolean) {
  await mkdir(join(server.folder, "updater"), { recursive: true });
  const result = {
    id: randomBytes(8).toString("hex"),
    from: OLD,
    to: NEW,
    worked,
    ...(!worked && { reason: "acasad doesn't answer" }),
    time: new Date().toISOString(),
  };
  await writeFile(join(server.folder, "updater/result.json"), JSON.stringify(result));
}

const say = (text: string, values: Record<string, string>) =>
  text.replace(/\{(\w+)\}/g, (_, name: string) => values[name] ?? name);

async function openUpdates(page: Page, texts: Texts) {
  await page.getByRole("link", { name: texts.navSettings, exact: true }).click();
  await page.getByRole("link", { name: texts.navUpdates }).click();
}

/** Looks for updates, and finds the new version. */
async function find(page: Page, texts: Texts) {
  await openUpdates(page, texts);
  await expect(page.getByRole("heading", { name: texts.updateNotLooked })).toBeVisible();
  await check(page);
  await page.getByRole("button", { name: texts.updateLook }).click();
  await expect(
    page.getByRole("heading", { name: say(texts.updateNew, { version: "98.1.0" }) }),
  ).toBeVisible();
}

async function begin(page: Page, texts: Texts, server: Server, button = texts.updateButton) {
  await page.getByRole("button", { name: button, exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel(texts.passwordLabel, { exact: true }).fill(server.owner.password);
  await dialog.getByRole("button", { name: texts.updateButton }).click();
  await expect(dialog).toBeHidden();
}

/** acasa is replaced, and an open page comes back by itself. */
async function replace(page: Page, texts: Texts, server: Server, worked: boolean) {
  await expect(page.getByText(texts.updateInstalling)).toBeVisible();
  await server.switchOff();
  await expect(page.getByRole("heading", { name: texts.updatingTitle })).toBeVisible();
  await check(page);
  await ends(server, worked);
  await server.switchOn();
}

test("an update that works", async ({ page, server, site, texts }) => {
  test.setTimeout(60_000);
  await server.claim(page);
  await page.goto("/");
  await find(page, texts);
  await expect(page.getByText("<b>Not bold</b>")).toBeVisible(); // it is only text
  await check(page);

  await page.getByRole("link", { name: texts.navHome, exact: true }).click();
  const isNew = say(texts.updateNew, { version: "98.1.0" });
  await expect(page.getByRole("main").getByText(isNew)).toBeVisible();
  // The sidebar says it on every page. A phone has none.
  if ((page.viewportSize()?.width ?? 0) >= 760)
    await expect(page.getByRole("link", { name: isNew })).toHaveAttribute(
      "href",
      "/settings/updates",
    );
  await check(page);
  await page.getByRole("link", { name: texts.updateShow }).click();

  await page.getByRole("button", { name: texts.updateButton, exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel(texts.passwordLabel, { exact: true }).fill("a wrong password");
  await dialog.getByRole("button", { name: texts.updateButton }).click();
  await expect(dialog.getByLabel(texts.passwordLabel, { exact: true })).toHaveAccessibleDescription(
    texts.errorWrongSignIn,
  );
  await check(page);
  await dialog.getByRole("button", { name: texts.cancel }).click();

  site.isSlow = true;
  // This answer is from the beginning of the download, and arrives after the
  // last news. Nothing comes after it, because the connection stands still.
  const progress = page.getByRole("progressbar");
  const isLate = page.waitForResponse("**/api/v1/updates");
  await page.route(
    "**/api/v1/updates",
    async (route) => {
      const answer = await route.fetch();
      const status: Updates = await answer.json();
      if (!status.job) throw new Error("the answer has no job");
      await expect(progress).toHaveAttribute("value", String(SIZE / 2));
      const job = { ...status.job, step: "", done: 0, total: 0 };
      await route.fulfill({ response: answer, json: { ...status, job } });
    },
    { times: 1 },
  );
  await begin(page, texts, server);
  await (await isLate).finished();
  await expect(progress).toHaveAttribute("value", String(SIZE / 2));
  await check(page);
  site.speedUp();
  await replace(page, texts, server, true);

  await page
    .getByRole("heading", { level: 2, name: texts.navUpdates })
    .waitFor({ timeout: 15_000 });
  await page.getByRole("link", { name: texts.navHome, exact: true }).click();
  const worked = page.getByRole("heading", {
    name: say(texts.updateWorked, { version: "98.1.0" }),
  });
  await expect(worked).toBeVisible();
  await check(page);
  await page.getByRole("button", { name: texts.done }).click();
  await expect(worked).toBeHidden();
  await page.reload();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(worked).toBeHidden();
});

test("an update that goes back", async ({ page, server, texts }) => {
  test.setTimeout(60_000);
  await server.claim(page);
  await page.goto("/");
  await find(page, texts);
  await begin(page, texts, server);
  await replace(page, texts, server, false);

  await expect(page.getByRole("heading", { name: texts.updateFailed })).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByText(say(texts.updateFailedText, { version: "98.0.0" }))).toBeVisible();
  await expect(page.getByText(texts.updateWentBack)).toBeVisible();
  await check(page);
  await page.getByRole("button", { name: texts.done }).click();

  // It isn't announced again, but somebody can try again.
  await page.getByRole("link", { name: texts.navHome, exact: true }).click();
  await expect(page.getByText(texts.homeFine)).toBeVisible();
  await expect(page.getByRole("link", { name: texts.updateShow })).toBeHidden();
  await openUpdates(page, texts);
  await begin(page, texts, server, texts.tryAgain);
  await expect(page.getByText(texts.updateInstalling)).toBeVisible();
});

test("stopping the download, and a website that is down", async ({ page, server, site, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await find(page, texts);
  site.isSlow = true;
  await begin(page, texts, server);
  await page.getByRole("button", { name: texts.updateStop }).click();
  await expect(page.getByText(texts.updateStopped)).toBeVisible();
  await expect(page.getByRole("button", { name: texts.updateButton, exact: true })).toBeVisible();

  site.isDown = true;
  await page.getByRole("button", { name: texts.updateLook }).click();
  await expect(page.getByText(texts.updateUnreachable)).toBeVisible();
  await check(page);
  const daily = page.getByRole("checkbox", { name: texts.updateDaily });
  await expect(daily).toBeChecked();
  await daily.uncheck();
  await page.reload();
  await expect(daily).not.toBeChecked();
});

test("a member only learns that the page comes back", async ({ page, server, texts, browser }) => {
  test.setTimeout(60_000);
  await server.claim(page);
  await server.addMember();
  const context = await browser.newContext({ baseURL: server.url });
  const other = await context.newPage();
  await other.request.post("/api/v1/session", { data: server.member });
  await other.goto("/");
  await expect(other.getByRole("heading", { level: 1 })).toBeVisible();
  await page.goto("/");
  await find(page, texts);
  await expect(other.getByRole("link", { name: /Updates|Actualiz/ })).toHaveCount(0);
  await begin(page, texts, server);
  await expect(page.getByText(texts.updateInstalling)).toBeVisible();
  await server.switchOff();
  await expect(other.getByText(/comes back by itself|revine singură/)).toBeVisible();
  await ends(server, true);
  await server.switchOn();
  await expect(other.getByText(/comes back by itself|revine singură/)).toBeHidden({
    timeout: 15_000,
  });
  await expect(other.getByRole("heading", { level: 1 })).toBeVisible();
  await context.close();
});

// The programs of "make build", without a key.
base("a version that doesn't look for updates", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/updates");
  await expect(page.getByRole("heading", { name: texts.updateNotYet })).toBeVisible();
  await expect(page.getByRole("button", { name: texts.updateLook })).toBeHidden();
  await check(page);
});
