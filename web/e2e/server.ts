// A real server for each test: acasad, and acasa-hostd in its fake mode.
import { type ChildProcess, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { DatabaseSync } from "node:sqlite";

import { AxeBuilder } from "@axe-core/playwright";
import { test as base, expect, type Page } from "@playwright/test";

import en from "../src/texts/en.json" with { type: "json" };
import ro from "../src/texts/ro.json" with { type: "json" };

/** What "make build" made. */
const programs = resolve(import.meta.dirname, "../../bin");
/** The same as v98.0.0, but it trusts the test key. "make e2e" builds it. */
export const testPrograms = resolve(import.meta.dirname, "../../.dev/e2e-bin");

export async function freePort(): Promise<number> {
  const probe = createServer();
  await new Promise<void>((done) => {
    probe.listen(0, "127.0.0.1", done);
  });
  const address = probe.address();
  await new Promise((done) => {
    probe.close(done);
  });
  if (typeof address !== "object" || !address) throw new Error("no free port");
  return address.port;
}

function isRunning(child: ChildProcess | undefined): child is ChildProcess {
  return !!child && child.exitCode === null && child.signalCode === null;
}

/** Starts a program, and waits until it says that it is ready. */
async function start(
  folder: string,
  name: string,
  args: string[],
  onSpawn?: (child: ChildProcess) => void,
): Promise<{ process: ChildProcess; output: string }> {
  const child = spawn(join(folder, name), args, { stdio: ["ignore", "ignore", "pipe"] });
  onSpawn?.(child);
  let output = "";
  await new Promise<void>((done, fail) => {
    child.on("error", fail);
    child.on("exit", () => fail(new Error(`${name} stopped: ${output}`)));
    child.stderr.on("data", (text: Buffer) => {
      output += text.toString();
      if (output.includes("is ready")) done();
    });
  });
  return { process: child, output };
}

async function stop(child: ChildProcess | undefined) {
  if (!isRunning(child)) return;
  await new Promise<void>((done) => {
    child.on("exit", () => done());
    child.kill();
  });
}

export class Server {
  readonly owner = { name: "Ana", password: randomBytes(12).toString("hex") };
  readonly member = { name: "Ion", password: randomBytes(12).toString("hex") };
  readonly url: string;
  code = "";
  private acasad: ChildProcess | undefined;
  private hostd: ChildProcess | undefined;
  private filed: ChildProcess | undefined;
  readonly folder: string;
  private readonly programs: string;
  private readonly releases: string | undefined;
  private readonly port: number;

  /** With the address of a website with releases, it is a version for tests. */
  constructor(folder: string, port: number, releases?: string) {
    this.programs = releases ? testPrograms : programs;
    this.releases = releases;
    this.folder = folder;
    this.port = port;
    this.url = `http://127.0.0.1:${port}`;
  }

  /** The file with the admin passwords breaks, for example with its disk. */
  async damageAdmins() {
    await stop(this.acasad);
    await stop(this.hostd);
    await writeFile(join(this.folder, "hostd/state/admin-credentials.json"), "damaged");
    await this.start();
  }

  async start() {
    const { output } = await start(
      this.programs,
      "acasa-hostd",
      [
        "--fake",
        "--socket",
        join(this.folder, "h.sock"),
        "--dir",
        join(this.folder, "hostd"),
        ...(this.releases ? ["--releases", this.releases] : []),
      ],
      (child) => {
        this.hostd = child;
      },
    );
    this.code = /^[A-Z0-9]{4}(-[A-Z0-9]{4})+$/m.exec(output)?.[0] ?? "";
    await this.switchOn();
  }

  async switchOn() {
    await start(
      this.programs,
      "acasad",
      [
        "--fake",
        "--listen",
        `127.0.0.1:${this.port}`,
        "--database",
        join(this.folder, "acasa.db"),
        "--host-socket",
        join(this.folder, "h.sock"),
        ...(this.releases ? ["--releases", this.releases] : []),
      ],
      (child) => {
        this.acasad = child;
      },
    );
  }

  switchOff = () => stop(this.acasad);

  /**
   * The gateway knows an app, and its door is open, without
   * installing it: this writes it into the database while acasad is off. Returns the port of the app.
   */
  async addApp(id: string, target: number, port?: number): Promise<number> {
    const its = port ?? (await freePort());
    await this.switchOff();
    const database = new DatabaseSync(join(this.folder, "acasa.db"));
    database
      .prepare("INSERT INTO apps (id, port, target, open) VALUES (?, ?, ?, 1)")
      .run(id, its, `127.0.0.1:${target}`);
    database.close();
    // acasa-hostd knows it too. Otherwise acasad forgets it when it starts.
    const folder = join(this.folder, "hostd/apps", id, ".acasa");
    await mkdir(folder, { recursive: true });
    await writeFile(
      join(folder, "app.json"),
      JSON.stringify({ format: 1, app: id, version: "1.0.0", secrets: {}, ever_finished: true }),
    );
    await this.switchOn();
    return its;
  }

  /**
   * Seeds alerts (and optional delivery rows) directly into SQLite while acasad is
   * paused, for deterministic inbox, member-isolation and delivery-status E2E tests.
   */
  async seedAlerts(
    items: {
      id: string;
      accountName?: string | null;
      severity: "info" | "warning" | "critical";
      code: string;
      params?: Record<string, string>;
      createdAt?: number;
      readAt?: number | null;
    }[],
    deliveries: {
      alertId: string;
      channelId: string;
      state: "sent" | "failed";
      errorCode?: string;
      attemptedAt?: number;
    }[] = [],
  ) {
    await this.switchOff();
    const database = new DatabaseSync(join(this.folder, "acasa.db"));
    const findAccount = database.prepare("SELECT id FROM accounts WHERE lower(name) = lower(?)");
    const insertAlert = database.prepare(
      "INSERT INTO alerts (id, account_id, severity, code, params, read_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
    );
    const insertDelivery = database.prepare(
      "INSERT INTO alert_deliveries (alert_id, channel_id, state, error_code, attempted_at) VALUES (?, ?, ?, ?, ?)",
    );
    const now = Date.now();
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      if (!item) continue;
      let accountId: string | null = null;
      if (item.accountName) {
        const row = findAccount.get(item.accountName);
        if (!row || typeof row["id"] !== "string")
          throw new Error(`account not found: ${item.accountName}`);
        accountId = row["id"];
      }
      insertAlert.run(
        item.id,
        accountId,
        item.severity,
        item.code,
        JSON.stringify(item.params ?? {}),
        item.readAt ?? null,
        item.createdAt ?? now - (items.length - i) * 1000,
      );
    }
    for (const d of deliveries) {
      insertDelivery.run(d.alertId, d.channelId, d.state, d.errorCode ?? "", d.attemptedAt ?? now);
    }
    database.close();
    await this.switchOn();
  }

  /** Starts acasa-filed on a temporary socket, for measuring all three programs together. */
  async startFileWorker() {
    if (isRunning(this.filed)) return;
    await start(
      programs,
      "acasa-filed",
      ["--socket", join(this.folder, "filed.sock"), "--folder", this.folder],
      (child) => {
        this.filed = child;
      },
    );
  }

  /** Process IDs of every running acasa program in this test server. */
  pids(): { name: string; pid: number }[] {
    const list: { name: string; pid: number }[] = [];
    for (const [name, child] of [
      ["acasad", this.acasad],
      ["acasa-hostd", this.hostd],
      ["acasa-filed", this.filed],
    ] as const) {
      if (isRunning(child) && child.pid) list.push({ name, pid: child.pid });
    }
    return list;
  }

  async stop() {
    await this.switchOff();
    await stop(this.filed);
    await stop(this.hostd);
    await rm(this.folder, { recursive: true });
  }

  private async call(method: string, path: string, token: string, body?: object) {
    const answer = await fetch(`${this.url}/api/v1/${path}`, {
      method,
      headers: { "Content-Type": "application/json", Authorization: `Bearer ${token}` },
      ...(body && { body: JSON.stringify(body) }),
    });
    if (!answer.ok) throw new Error(`${method} ${path}: ${answer.status}`);
    return answer.status === 204 ? undefined : answer.json();
  }

  /** Signs in like an app, which gets the session itself. */
  async tokenOf(person: { name: string; password: string }): Promise<string> {
    return (await this.call("POST", "session", "", { ...person, want_token: true })).token;
  }

  /** Ion has an account too, and has chosen a password already. */
  async addMember() {
    const first = { name: this.member.name, password: randomBytes(12).toString("hex") };
    await this.call("POST", "accounts", await this.tokenOf(this.owner), first);
    await this.call("POST", "password/change", await this.tokenOf(first), {
      old_password: first.password,
      new_password: this.member.password,
    });
  }

  /** Ana signs out every browser from another device. */
  async endBrowsers() {
    const token = await this.tokenOf(this.owner);
    const all: { id: string; current: boolean }[] = await this.call("GET", "sessions", token);
    for (const { id, current } of all)
      if (!current) await this.call("DELETE", `sessions/${id}`, token);
  }

  /** Makes Ana the owner, and signs this browser in. */
  async claim(page: Page) {
    const answer = await page.request.post("/api/v1/setup", {
      data: { code: this.code, ...this.owner },
    });
    expect(answer.ok()).toBe(true);
  }
}

export type Texts = typeof en;

export const test = base.extend<{ releases: string | undefined; server: Server; texts: Texts }>({
  releases: [undefined, { option: true }],
  server: async ({ releases }, use) => {
    const folder = await mkdtemp(join(tmpdir(), "acasa-e2e-"));
    const server = new Server(folder, await freePort(), releases);
    await server.start();
    await use(server);
    await server.stop();
  },
  baseURL: async ({ server }, use) => use(server.url),
  texts: async ({ locale }, use) => use(locale === "ro-RO" ? ro : en),
});

/** Signs out through the page about one's own account. */
/** Opens a page by its link. A phone has those without a place in its bar in the settings. */
export async function openPage(page: Page, texts: typeof en, name: keyof typeof en) {
  const link = page.getByRole("link", { name: texts[name] }).first();
  const settings = page.getByRole("link", { name: texts.navSettings, exact: true });
  await expect(settings).toBeVisible();
  if (!(await link.isVisible())) await settings.click();
  await link.click();
}

export async function signOut(page: Page, texts: typeof en) {
  await page.getByRole("link", { name: texts.navAccount }).click();
  const here = page.getByRole("listitem").filter({ hasText: texts.deviceThis });
  await here.getByRole("button", { name: texts.signOut }).click();
}

/** Every page must pass this: readable for everybody, and never wider than the screen. */
export async function check(page: Page) {
  // In the middle of a transition, a button is paler than anybody will see it.
  await page.evaluate(() =>
    Promise.allSettled(
      document
        .getAnimations()
        .filter((a) => a.effect?.getComputedTiming().endTime !== Infinity) // a wave never ends
        .map((a) => a.finished),
    ),
  );
  const { violations } = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.html).join(" ")}`)).toEqual([]);
  const tooWide = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(tooWide).toBe(0);
}

export { expect };
