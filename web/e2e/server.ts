// A real server for each test: acasad, and acasa-hostd in its fake mode.
import { type ChildProcess, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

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

/** Starts a program, and waits until it says that it is ready. */
async function start(
  folder: string,
  name: string,
  args: string[],
): Promise<{ process: ChildProcess; output: string }> {
  const child = spawn(join(folder, name), args, { stdio: ["ignore", "ignore", "pipe"] });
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
  if (!child || child.exitCode !== null) return;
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
    const { process: child, output } = await start(this.programs, "acasa-hostd", [
      "--fake",
      "--socket",
      join(this.folder, "h.sock"),
      "--dir",
      join(this.folder, "hostd"),
    ]);
    this.hostd = child;
    this.code = /^[A-Z0-9]{4}(-[A-Z0-9]{4})+$/m.exec(output)?.[0] ?? "";
    await this.switchOn();
  }

  async switchOn() {
    const { process: child } = await start(this.programs, "acasad", [
      "--listen",
      `127.0.0.1:${this.port}`,
      "--database",
      join(this.folder, "acasa.db"),
      "--host-socket",
      join(this.folder, "h.sock"),
      ...(this.releases ? ["--releases", this.releases] : []),
    ]);
    this.acasad = child;
  }

  switchOff = () => stop(this.acasad);

  async stop() {
    await this.switchOff();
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

  private async tokenOf(person: { name: string; password: string }): Promise<string> {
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
