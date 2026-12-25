// A real server for each test: acasad, and acasa-hostd in its fake mode.
import { type ChildProcess, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { DatabaseSync } from "node:sqlite";

import { AxeBuilder } from "@axe-core/playwright";
import { test as base, expect, type Page } from "@playwright/test";

import en from "../src/texts/en.json" with { type: "json" };
import ro from "../src/texts/ro.json" with { type: "json" };

const programs = resolve(import.meta.dirname, "../../bin");

async function freePort(): Promise<number> {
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
  name: string,
  args: string[],
  onSpawn?: (child: ChildProcess) => void,
): Promise<{ process: ChildProcess; output: string }> {
  const child = spawn(join(programs, name), args, { stdio: ["ignore", "ignore", "pipe"] });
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
  private readonly folder: string;
  private readonly port: number;

  constructor(folder: string, port: number) {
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
      "acasa-hostd",
      ["--fake", "--socket", join(this.folder, "h.sock"), "--dir", join(this.folder, "hostd")],
      (child) => {
        this.hostd = child;
      },
    );
    this.code = /^[A-Z0-9]{4}(-[A-Z0-9]{4})+$/m.exec(output)?.[0] ?? "";
    await this.switchOn();
  }

  async switchOn() {
    await start(
      "acasad",
      [
        "--fake",
        "--listen",
        `127.0.0.1:${this.port}`,
        "--database",
        join(this.folder, "acasa.db"),
        "--host-socket",
        join(this.folder, "h.sock"),
      ],
      (child) => {
        this.acasad = child;
      },
    );
  }

  switchOff = () => stop(this.acasad);

  /**
   * The gateway knows an app, and its door is open. Nothing installs apps yet, so
   * this writes it into the database while acasad is off. Returns the port of the app.
   */
  async addApp(id: string, target: number, port?: number): Promise<number> {
    const its = port ?? (await freePort());
    await this.switchOff();
    const database = new DatabaseSync(join(this.folder, "acasa.db"));
    database
      .prepare("INSERT INTO apps (id, port, target, open) VALUES (?, ?, ?, 1)")
      .run(id, its, `127.0.0.1:${target}`);
    database.close();
    await this.switchOn();
    return its;
  }

  /** Starts acasa-filed on a temporary socket, for measuring all three programs together. */
  async startFileWorker() {
    if (isRunning(this.filed)) return;
    await start(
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

export const test = base.extend<{ server: Server; texts: Texts }>({
  // oxlint-disable-next-line no-empty-pattern -- Playwright wants a pattern here
  server: async ({}, use) => {
    const server = new Server(await mkdtemp(join(tmpdir(), "acasa-e2e-")), await freePort());
    await server.start();
    await use(server);
    await server.stop();
  },
  baseURL: async ({ server }, use) => use(server.url),
  texts: async ({ locale }, use) => use(locale === "ro-RO" ? ro : en),
});

/** Signs out through the page about one's own account. */
export async function signOut(page: Page, texts: typeof en) {
  await page.getByRole("link", { name: texts.navAccount }).click();
  const here = page.getByRole("listitem").filter({ hasText: texts.deviceThis });
  await here.getByRole("button", { name: texts.signOut }).click();
}

/** Every page must pass this: readable for everybody, and never wider than the screen. */
export async function check(page: Page) {
  // In the middle of a transition, a button is paler than anybody will see it.
  await page.evaluate(() => Promise.allSettled(document.getAnimations().map((a) => a.finished)));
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
