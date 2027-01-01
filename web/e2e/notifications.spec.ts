import {
  createServer as createHttpServer,
  request as httpRequest,
  type Server as HttpServer,
  type ServerResponse,
} from "node:http";
import { createServer as createNetServer, type Server as NetServer } from "node:net";

import type { Page } from "@playwright/test";
import { createIntl, createIntlCache } from "react-intl";

import type { Alert, Event as ServerEvent } from "../src/api";
import { check, expect, test, type Texts } from "./server";

const formatMsg = (
  locale: string,
  texts: Texts,
  id: keyof Texts,
  values?: Record<string, string | number>,
) => createIntl({ locale, messages: texts }, createIntlCache()).formatMessage({ id }, values);

const inboxHeading = (page: Page, texts: Texts) =>
  page.getByRole("heading", { level: 1, name: texts.navAlerts });

const channelsHeading = (page: Page, texts: Texts) =>
  page.getByRole("heading", { level: 2, name: texts.navAlertChannels });

/** Starts a fake local-only HTTP server on 127.0.0.1 (for ntfy or webhook tests). */
async function startFakeHttp(
  onRequest: (req: {
    method: string;
    url: string;
    headers: Record<string, string | string[] | undefined>;
    body: string;
  }) => { status: number; body?: string },
): Promise<{ url: string; close: () => Promise<void> }> {
  const srv: HttpServer = createHttpServer((req, res) => {
    let body = "";
    req.setEncoding("utf8");
    req.on("data", (chunk: string) => {
      body += chunk;
    });
    req.on("end", () => {
      const reply = onRequest({
        method: req.method ?? "GET",
        url: req.url ?? "/",
        headers: req.headers,
        body,
      });
      res.writeHead(reply.status, { "Content-Type": "text/plain" });
      res.end(reply.body ?? "ok");
    });
  });
  await new Promise<void>((done) => {
    srv.listen(0, "127.0.0.1", done);
  });
  const addr = srv.address();
  if (typeof addr !== "object" || !addr) throw new Error("fake http failed");
  return {
    url: `http://127.0.0.1:${addr.port}`,
    close: () =>
      new Promise<void>((done) => {
        srv.close(() => done());
        srv.closeAllConnections();
      }),
  };
}

/** Starts a minimal local-only SMTP server on 127.0.0.1 (no TLS, accepts AUTH PLAIN). */
async function startFakeSmtp(): Promise<{
  port: number;
  messages: string[];
  close: () => Promise<void>;
}> {
  const messages: string[] = [];
  const srv: NetServer = createNetServer((socket) => {
    socket.setEncoding("utf8");
    socket.write("220 127.0.0.1 ESMTP fake\r\n");
    let buf = "";
    let inData = false;
    let data = "";
    socket.on("data", (chunk: string) => {
      buf += chunk;
      while (true) {
        if (inData) {
          const end = buf.indexOf("\r\n.\r\n");
          if (end < 0) return;
          data += buf.slice(0, end);
          buf = buf.slice(end + 5);
          inData = false;
          messages.push(data);
          data = "";
          socket.write("250 OK\r\n");
          continue;
        }
        const nl = buf.indexOf("\r\n");
        if (nl < 0) return;
        const line = buf.slice(0, nl);
        buf = buf.slice(nl + 2);
        const upper = line.toUpperCase();
        if (upper.startsWith("EHLO") || upper.startsWith("HELO")) {
          socket.write("250-127.0.0.1\r\n250 AUTH PLAIN\r\n");
        } else if (upper.startsWith("AUTH ")) {
          socket.write("235 Authentication succeeded\r\n");
        } else if (upper.startsWith("MAIL FROM:") || upper.startsWith("RCPT TO:")) {
          socket.write("250 OK\r\n");
        } else if (upper === "DATA") {
          inData = true;
          socket.write("354 End data with <CR><LF>.<CR><LF>\r\n");
        } else if (upper === "QUIT") {
          socket.write("221 Bye\r\n");
          socket.end();
        } else {
          socket.write("250 OK\r\n");
        }
      }
    });
  });
  await new Promise<void>((done) => {
    srv.listen(0, "127.0.0.1", done);
  });
  const addr = srv.address();
  if (typeof addr !== "object" || !addr) throw new Error("fake smtp failed");
  return {
    port: addr.port,
    messages,
    close: () =>
      new Promise<void>((done) => {
        srv.close(() => done());
      }),
  };
}

/**
 * Local reverse proxy in front of acasad that forwards everything untouched,
 * while letting the test inject a real SSE "alert" frame into active /api/v1/events streams.
 */
async function startSseProxy(targetUrl: string): Promise<{
  url: string;
  waitConnected: () => Promise<void>;
  push: (event: ServerEvent) => void;
  close: () => Promise<void>;
}> {
  const target = new URL(targetUrl);
  const streams = new Set<ServerResponse>();
  const waiters: (() => void)[] = [];

  const srv = createHttpServer((req, res) => {
    const upstream = httpRequest(
      {
        hostname: target.hostname,
        port: target.port,
        path: req.url,
        method: req.method,
        headers: { ...req.headers, host: target.host },
      },
      (up) => {
        res.writeHead(up.statusCode ?? 500, up.headers);
        if (req.url?.startsWith("/api/v1/events") && up.statusCode === 200) {
          streams.add(res);
          for (const wake of waiters.splice(0)) wake();
          res.on("close", () => {
            streams.delete(res);
            upstream.destroy();
          });
        }
        up.pipe(res);
      },
    );
    upstream.on("error", () => {
      if (!res.headersSent) res.writeHead(502);
      res.end();
    });
    req.pipe(upstream);
  });

  await new Promise<void>((done) => {
    srv.listen(0, "127.0.0.1", done);
  });
  const addr = srv.address();
  if (typeof addr !== "object" || !addr) throw new Error("proxy failed");
  return {
    url: `http://127.0.0.1:${addr.port}`,
    waitConnected: () =>
      streams.size > 0
        ? Promise.resolve()
        : new Promise<void>((done) => {
            waiters.push(done);
          }),
    push: (event: ServerEvent) => {
      const frame = `data: ${JSON.stringify(event)}\n\n`;
      for (const stream of streams) stream.write(frame);
    },
    close: () =>
      new Promise<void>((done) => {
        srv.close(() => done());
        srv.closeAllConnections(); // the browser keeps some open, and close() waits for them
      }),
  };
}

test("a new alert appears in two tabs without reloading, and read/delete stay in sync", async ({
  page,
  context,
  server,
  texts,
  locale,
}) => {
  const proxy = await startSseProxy(server.url);
  try {
    const setup = await page.request.post(`${proxy.url}/api/v1/setup`, {
      data: { code: server.code, ...server.owner },
    });
    expect(setup.ok()).toBe(true);

    const other = await context.newPage();
    await page.goto(`${proxy.url}/alerts`);
    await other.goto(`${proxy.url}/`);
    await expect(inboxHeading(page, texts)).toBeVisible();
    await expect(other.getByText(texts.homeFine)).toBeVisible();

    // Unread count stays quiet when it is zero.
    await expect(page.getByRole("link", { name: texts.navAlerts, exact: true })).toBeVisible();
    await expect(other.getByRole("link", { name: texts.navAlerts, exact: true })).toBeVisible();
    await proxy.waitConnected();

    // Push a brand-new alert over the real SSE stream and confirm both tabs update live.
    const liveAlert1: Alert = {
      id: "live-alert-1",
      severity: "warning",
      code: "disk_space_low",
      params: { free: "3.2 GB", percent: "8" },
      created_at: new Date().toISOString(),
    };
    proxy.push({ type: "alert", alert: liveAlert1 });

    await expect(page.getByText(texts.alertDiskSpaceLowTitle)).toBeVisible();
    await expect(page.getByText(/3\.2 GB/)).toBeVisible();
    const unread1 = formatMsg(locale ?? "en-GB", texts, "alertsUnreadLabel", { count: 1 });
    await expect(page.getByRole("link", { name: unread1 })).toBeVisible();
    await expect(other.getByRole("link", { name: unread1 })).toBeVisible();

    // Push a second critical plural alert (tests Romanian 2-form plural too).
    const liveAlert2: Alert = {
      id: "live-alert-2",
      severity: "critical",
      code: "btrfs_missing_device",
      params: { count: "2" },
      created_at: new Date().toISOString(),
    };
    proxy.push({ type: "alert", alert: liveAlert2 });
    const unread2 = formatMsg(locale ?? "en-GB", texts, "alertsUnreadLabel", { count: 2 });
    await expect(page.getByRole("link", { name: unread2 })).toBeVisible();
    await expect(other.getByRole("link", { name: unread2 })).toBeVisible();
    await expect(page.getByText(texts.alertSeverityCritical)).toBeVisible();
    await check(page);

    // The home page isn't calm beside it, and says where to go.
    await expect(other.getByText(texts.homeAlert)).toBeVisible();
    await expect(other.getByText(texts.homeFine)).toBeHidden();
    await check(other);
    await other
      .getByText(texts.homeAlertText)
      .locator("..")
      .getByRole("link", { name: texts.navAlerts })
      .click();
    await expect(inboxHeading(other, texts)).toBeVisible();
  } finally {
    await proxy.close();
  }
});

test("inbox actions: optimistic read with rollback on error, mark all read, and server-waited delete", async ({
  page,
  context,
  server,
  texts,
  locale,
}) => {
  await server.claim(page);
  await server.seedAlerts([
    {
      id: "alert-1",
      severity: "warning",
      code: "disk_space_low",
      params: { free: "4.5 GB", percent: "12" },
    },
    {
      id: "alert-2",
      severity: "critical",
      code: "hostd_unavailable",
    },
  ]);

  const other = await context.newPage();
  await page.goto("/alerts");
  await other.goto("/");
  const unread2 = formatMsg(locale ?? "en-GB", texts, "alertsUnreadLabel", { count: 2 });
  await expect(page.getByRole("link", { name: unread2 })).toBeVisible();
  await expect(other.getByRole("link", { name: unread2 })).toBeVisible();
  await expect(other.getByText(texts.homeAlert)).toBeVisible();

  // Simulate an error on mark-as-read to confirm optimistic update rolls back cleanly.
  await page.route("**/api/v1/alerts/alert-2/read", (route) =>
    route.fulfill({ status: 500, json: { code: "internal_error" } }),
  );
  const hostdRow = page
    .getByRole("main")
    .getByRole("listitem")
    .filter({ hasText: texts.alertHostdUnavailableTitle });
  await hostdRow.getByRole("button", { name: texts.alertsMarkRead }).click();
  await expect(page.getByRole("alert")).toHaveText(texts.errorGeneral);
  await expect(hostdRow.getByRole("button", { name: texts.alertsMarkRead })).toBeVisible();
  await page.unroute("**/api/v1/alerts/alert-2/read");

  // Mark one alert read for real: both tabs drop to 1 unread.
  await hostdRow.getByRole("button", { name: texts.alertsMarkRead }).click();
  const unread1 = formatMsg(locale ?? "en-GB", texts, "alertsUnreadLabel", { count: 1 });
  await expect(page.getByRole("link", { name: unread1 })).toBeVisible();
  await expect(other.getByRole("link", { name: unread1 })).toBeVisible();
  await expect(other.getByText(texts.homeFine)).toBeVisible();

  // Mark all remaining read: header badge becomes quiet in both tabs.
  await page.getByRole("button", { name: texts.alertsMarkAllRead }).click();
  await expect(page.getByRole("link", { name: texts.navAlerts, exact: true })).toBeVisible();
  await expect(other.getByRole("link", { name: texts.navAlerts, exact: true })).toBeVisible();

  // Deleting waits for the server (never optimistic) via confirmation dialog.
  const { promise: allowDelete, resolve: finishDelete } = Promise.withResolvers<void>();
  await page.route("**/api/v1/alerts/alert-2", async (route) => {
    if (route.request().method() === "DELETE") {
      await allowDelete;
      await route.continue();
    } else {
      await route.continue();
    }
  });
  await hostdRow.getByRole("button", { name: texts.alertsDelete }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: texts.alertsDelete }).click();
  // Dialog stays open and row remains in DOM while server has not answered yet.
  await expect(dialog).toBeVisible();
  await expect(page.locator("li", { hasText: texts.alertHostdUnavailableTitle })).toBeVisible();
  finishDelete();
  await expect(dialog).toBeHidden();
  await expect(hostdRow).toBeHidden();
  await check(page);
});

test("a member sees no channels and no alerts of others", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.addMember();
  await server.seedAlerts([
    {
      id: "sys-alert",
      accountName: null,
      severity: "critical",
      code: "database_damaged",
    },
    {
      id: "owner-alert",
      accountName: server.owner.name,
      severity: "warning",
      code: "memory_low",
      params: { available: "120 MiB" },
    },
    {
      id: "member-alert",
      accountName: server.member.name,
      severity: "info",
      code: "clock_ok",
    },
  ]);

  await page.request.post("/api/v1/session", { data: server.member });
  expect((await page.request.get("/api/v1/notifications/channels")).status()).toBe(403);

  await page.goto("/alerts");
  await expect(inboxHeading(page, texts)).toBeVisible();
  await expect(page.getByText(texts.alertClockOkTitle)).toBeVisible();
  await expect(page.getByText(texts.alertDatabaseDamagedTitle)).toBeHidden();
  await expect(page.getByText(texts.alertMemoryLowTitle)).toBeHidden();
  await expect(page.getByRole("link", { name: texts.channelsManageLink })).toBeHidden();
  await check(page);

  await page.goto("/alerts/channels");
  await expect(channelsHeading(page, texts)).toBeHidden();
  await expect(page.getByRole("link", { name: texts.navHome })).toBeVisible();
  await check(page);
});

test("admin manages email, ntfy and webhook channels safely without leaking secrets", async ({
  page,
  server,
  texts,
  locale,
}) => {
  test.setTimeout(60_000);
  await server.claim(page);

  const smtp = await startFakeSmtp();
  let ntfyStatus = 401;
  const ntfyAuths: (string | undefined)[] = [];
  const ntfy = await startFakeHttp(({ headers }) => {
    ntfyAuths.push(typeof headers.authorization === "string" ? headers.authorization : undefined);
    return { status: ntfyStatus };
  });
  const ntfy2 = await startFakeHttp(() => ({ status: 200 }));
  const webhookBodies: string[] = [];
  const webhookPaths: string[] = [];
  const webhook = await startFakeHttp(({ body, url }) => {
    webhookBodies.push(body);
    webhookPaths.push(url);
    return { status: 200 };
  });

  const smtpSecret = "smtp-secret-never-shown-91";
  const ntfySecret = "ntfy-token-never-shown-92";
  const ntfySecret2 = "ntfy-token-replacement-93";
  const hookSecret = "hook-secret-never-shown-94";
  const hookPath = "/hook-path-never-shown-95";

  try {
    await page.goto("/alerts/channels");
    await expect(channelsHeading(page, texts)).toBeVisible();
    await expect(page.getByText(texts.channelsNone)).toBeVisible();
    await check(page);

    // 1. Add email channel (127.0.0.1 fake SMTP, tls=none) and send test.
    await page.getByRole("button", { name: texts.channelAdd }).click();
    let dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel(texts.channelLanguageLabel, { exact: true })).toHaveValue(
      locale?.startsWith("ro") ? "ro" : "en",
    );
    await dialog.getByLabel(texts.nameLabel, { exact: true }).fill("Home mail");
    await dialog.getByLabel(texts.channelHostLabel, { exact: true }).fill("127.0.0.1");
    await dialog.getByLabel(texts.channelPortLabel, { exact: true }).fill(String(smtp.port));
    await dialog.getByLabel(texts.channelTlsLabel, { exact: true }).selectOption("none");
    await dialog.getByLabel(texts.channelUsernameLabel, { exact: true }).fill("acasa");
    await dialog.getByLabel(texts.channelFromLabel, { exact: true }).fill("acasa@example.test");
    await dialog.getByLabel(texts.channelToLabel, { exact: true }).fill("ana@example.test");
    await dialog.getByLabel(texts.channelSecretEmailLabel, { exact: true }).fill(smtpSecret);
    await dialog.getByRole("button", { name: texts.add }).click();
    await expect(dialog).toBeHidden();

    const mailRow = page.getByRole("main").getByRole("listitem").filter({ hasText: "Home mail" });
    await expect(mailRow).toContainText(texts.channelSecretStored);
    await mailRow.getByRole("button", { name: texts.channelTest }).click();
    await expect(mailRow.getByText(texts.channelTestSent)).toBeVisible();
    expect(smtp.messages.length).toBeGreaterThanOrEqual(1);

    // 2. Add ntfy channel; test fails with 401 -> plain-word auth error is shown.
    await page.getByRole("button", { name: texts.channelAdd }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByLabel(texts.nameLabel, { exact: true }).fill("Phone push");
    await dialog.getByLabel(texts.channelKindLabel, { exact: true }).selectOption("ntfy");
    await dialog.getByLabel(texts.channelNtfyServerLabel, { exact: true }).fill(ntfy.url);
    await dialog.getByLabel(texts.channelNtfyTopicLabel, { exact: true }).fill("acasa-home");
    await dialog.getByLabel(texts.channelSecretNtfyLabel, { exact: true }).fill(ntfySecret);
    await dialog.getByRole("button", { name: texts.add }).click();
    await expect(dialog).toBeHidden();

    const ntfyRow = page.getByRole("main").getByRole("listitem").filter({ hasText: "Phone push" });
    await ntfyRow.getByRole("button", { name: texts.channelTest }).click();
    await expect(ntfyRow.getByText(texts.channelErrorHttpError).first()).toBeVisible();

    // Edit keeping the secret (leave secret blank) -> fake ntfy still gets the stored token.
    await ntfyRow.getByRole("button", { name: texts.channelEdit }).click();
    dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel(texts.channelSecretNtfyLabel, { exact: true })).toHaveValue("");
    await dialog.getByLabel(texts.nameLabel, { exact: true }).fill("Phone alerts");
    await dialog.getByRole("button", { name: texts.save }).click();
    await expect(dialog).toBeHidden();

    const renamedNtfyRow = page
      .getByRole("main")
      .getByRole("listitem")
      .filter({ hasText: "Phone alerts" });
    ntfyStatus = 200;
    await renamedNtfyRow.getByRole("button", { name: texts.channelTest }).click();
    await expect(renamedNtfyRow.getByText(texts.channelTestSent)).toBeVisible();
    expect(ntfyAuths.at(-1)).toBe(`Bearer ${ntfySecret}`);

    // Edit changing destination -> explains why secret must be re-entered.
    await renamedNtfyRow.getByRole("button", { name: texts.channelEdit }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByLabel(texts.channelNtfyServerLabel, { exact: true }).fill(ntfy2.url);
    await expect(dialog.getByText(texts.channelSecretDestinationHelp)).toBeVisible();
    await dialog.getByLabel(texts.channelSecretNtfyLabel, { exact: true }).fill(ntfySecret2);
    await dialog.getByRole("button", { name: texts.save }).click();
    await expect(dialog).toBeHidden();

    // 3. Add webhook channel, test, turn off, and delete.
    await page.getByRole("button", { name: texts.channelAdd }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByLabel(texts.nameLabel, { exact: true }).fill("Home automation");
    await dialog.getByLabel(texts.channelKindLabel, { exact: true }).selectOption("webhook");
    await dialog
      .getByLabel(texts.channelWebhookUrlLabel, { exact: true })
      .fill(webhook.url + hookPath);
    await dialog.getByLabel(texts.channelSecretWebhookLabel, { exact: true }).fill(hookSecret);
    await dialog.getByRole("button", { name: texts.add }).click();
    await expect(dialog).toBeHidden();

    const hookRow = page
      .getByRole("main")
      .getByRole("listitem")
      .filter({ hasText: "Home automation" });
    await hookRow.getByRole("button", { name: texts.channelTest }).click();
    await expect(hookRow.getByText(texts.channelTestSent)).toBeVisible();
    expect(webhookBodies.at(-1)).toContain('"code":"test_alert"');
    await expect(hookRow).toContainText(webhook.url);

    // The address stays hidden and stored, also with a name that fits no phone.
    await hookRow.getByRole("button", { name: texts.channelEdit }).click();
    dialog = page.getByRole("dialog");
    const hookUrl = dialog.getByLabel(texts.channelWebhookUrlLabel, { exact: true });
    await expect(hookUrl).toHaveValue("");
    await expect(dialog.getByText(texts.channelWebhookUrlKeepHelp)).toBeVisible();
    await hookUrl.fill("https://chat.example/x");
    await expect(dialog.getByText(texts.channelSecretDestinationHelp)).toBeVisible();
    await hookUrl.fill("");
    await expect(dialog.getByText(texts.channelSecretDestinationHelp)).toBeHidden();
    const longName = `Home automation ${"x".repeat(100)}`;
    await dialog.getByLabel(texts.nameLabel, { exact: true }).fill(longName);
    await dialog.getByRole("button", { name: texts.save }).click();
    await expect(dialog).toBeHidden();
    await hookRow.getByRole("button", { name: texts.channelTest }).click();
    await expect.poll(() => webhookPaths).toEqual([hookPath, hookPath]);
    await hookRow.getByRole("button", { name: texts.channelEdit }).click();
    await expect(dialog).toContainText(longName);
    expect(await dialog.evaluate((box) => box.scrollWidth - box.clientWidth)).toBe(0);
    await dialog.getByRole("button", { name: texts.cancel }).click();

    // Secret must never appear in the page DOM or in API responses.
    const apiBody = await (await page.request.get("/api/v1/notifications/channels")).text();
    const pageHtml = await page.content();
    for (const secret of [smtpSecret, ntfySecret, ntfySecret2, hookSecret, hookPath]) {
      expect(apiBody).not.toContain(secret);
      expect(pageHtml).not.toContain(secret);
    }

    await hookRow.getByRole("button", { name: texts.channelTurnOff }).click();
    await expect(hookRow).toContainText(texts.channelDisabled);
    await check(page);

    // Seed an alert with delivery records and verify delivery outcomes show in Inbox.
    const channelsRaw: unknown = await (
      await page.request.get("/api/v1/notifications/channels")
    ).json();
    const channelIdByName = (wanted: string): string => {
      if (!Array.isArray(channelsRaw)) return "";
      for (const item of channelsRaw) {
        if (
          typeof item === "object" &&
          item !== null &&
          "id" in item &&
          "name" in item &&
          item.name === wanted &&
          typeof item.id === "string"
        ) {
          return item.id;
        }
      }
      return "";
    };
    const mailId = channelIdByName("Home mail");
    const ntfyId = channelIdByName("Phone alerts");
    expect(mailId).toBeTruthy();
    expect(ntfyId).toBeTruthy();

    await hookRow.getByRole("button", { name: texts.alertsDelete }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: texts.alertsDelete }).click();
    await expect(dialog).toBeHidden();
    await expect(hookRow).toBeHidden();

    await server.seedAlerts(
      [{ id: "delivered-1", severity: "critical", code: "disk_readonly" }],
      [
        { alertId: "delivered-1", channelId: mailId, state: "sent" },
        { alertId: "delivered-1", channelId: ntfyId, state: "failed", errorCode: "timeout" },
      ],
    );
    await page.goto("/alerts");
    const row = page
      .getByRole("main")
      .getByRole("listitem")
      .filter({ hasText: texts.alertDiskReadonlyTitle });
    await row.getByRole("button", { name: texts.alertsShowDeliveries }).click();
    await expect(row.getByText("Home mail")).toBeVisible();
    await expect(row.getByText(texts.alertsDeliverySent)).toBeVisible();
    await expect(row.getByText("Phone alerts")).toBeVisible();
    await expect(row.getByText(texts.channelErrorTimeout)).toBeVisible();
    await check(page);
  } finally {
    await Promise.all([smtp.close(), ntfy.close(), ntfy2.close(), webhook.close()]);
  }
});

test("loading, error, empty, 200-alert limit, and offline states", async ({
  page,
  server,
  texts,
  locale,
}) => {
  await server.claim(page);
  const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
  let mode: "error" | "empty" | "limit" | "live" = "error";
  await page.route("**/api/v1/alerts*", async (route) => {
    if (route.request().method() !== "GET" || mode === "live") {
      await route.continue();
      return;
    }
    if (mode === "error") {
      await gate;
      await route.fulfill({ status: 500, json: { code: "internal_error" } });
      return;
    }
    if (mode === "empty") {
      await route.fulfill({ json: { alerts: [], unread: 0 } });
      return;
    }
    const items: Alert[] = Array.from({ length: 200 }, (_, i) => ({
      id: `cap-${i}`,
      severity: "info",
      code: "clock_ok",
      params: {},
      created_at: new Date(Date.now() - i * 60_000).toISOString(),
      read_at: new Date().toISOString(),
    }));
    await route.fulfill({ json: { alerts: items, unread: 0 } });
  });

  await page.goto("/alerts");
  await expect(page.getByRole("status", { name: texts.alertsLoading })).toBeVisible();
  await check(page);

  openGate();
  await expect(page.getByRole("alert")).toHaveText(texts.errorGeneral);
  await check(page);

  mode = "empty";
  await page.getByRole("button", { name: texts.tryAgain }).click();
  await expect(page.getByText(texts.alertsNone)).toBeVisible();
  await check(page);

  mode = "limit";
  await page.reload();
  const limitText = formatMsg(locale ?? "en-GB", texts, "alertsLimitNotice", { count: 200 });
  await expect(page.getByText(limitText)).toBeVisible();

  // Offline handling against the real server.
  mode = "live";
  await server.seedAlerts([
    { id: "offline-1", severity: "warning", code: "memory_low", params: { available: "90 MiB" } },
  ]);
  await page.goto("/alerts");
  await expect(page.getByText(texts.alertMemoryLowTitle)).toBeVisible();
  await server.switchOff();
  const stale = page.getByText(texts.lastKnown.split("{")[0] ?? "");
  await expect(stale).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(texts.alertMemoryLowTitle)).toBeVisible();
  await check(page);
  await server.switchOn();
  await expect(stale).toBeHidden({ timeout: 15_000 });
});

test("whole alert flow by keyboard via search (Ctrl+K)", async ({ page, server, texts }) => {
  await server.claim(page);
  await server.seedAlerts([
    { id: "kb-1", severity: "warning", code: "clock_wrong", params: { year: "1970" } },
  ]);

  await page.goto("/");
  await expect(page.getByText(texts.homeFine)).toBeVisible();

  const mod = (await page.evaluate(() => /Mac|iPhone|iPad/.test(navigator.userAgent)))
    ? "Meta"
    : "Control";

  // Jump to Alerts inbox via Ctrl+K search.
  await page.keyboard.press(`${mod}+k`);
  await expect(page.getByRole("combobox")).toBeFocused();
  await page.keyboard.type(texts.navAlerts);
  await page.keyboard.press("Enter");
  await expect(inboxHeading(page, texts)).toBeVisible();
  await expect(page.getByText(texts.alertClockWrongTitle)).toBeVisible();

  // Mark read via keyboard.
  const markBtn = page.getByRole("button", { name: texts.alertsMarkRead });
  await markBtn.focus();
  await page.keyboard.press("Enter");
  await expect(markBtn).toBeHidden();

  // Jump to Alert channels via Ctrl+K search and open/close Add dialog with Escape.
  await page.keyboard.press(`${mod}+k`);
  await expect(page.getByRole("combobox")).toBeFocused();
  await page.keyboard.type(texts.settingsSectionNotifications);
  await page.keyboard.press("Enter");
  await expect(channelsHeading(page, texts)).toBeVisible();

  const addBtn = page.getByRole("button", { name: texts.channelAdd });
  await addBtn.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await check(page);
});
