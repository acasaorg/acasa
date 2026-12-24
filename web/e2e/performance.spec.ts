import { readFile } from "node:fs/promises";

import { expect, test } from "./server";

// Other programs on this computer can take the time that is measured here.
test.describe.configure({ retries: 2 });

/** Linux USER_HZ is always 100 ticks per second on amd64 and arm64. */
const ticksPerSecond = 100;

async function readProcessStats(pid: number): Promise<{ rssBytes: number; cpuTicks: number }> {
  const [status, stat] = await Promise.all([
    readFile(`/proc/${pid}/status`, "utf8"),
    readFile(`/proc/${pid}/stat`, "utf8"),
  ]);
  const rssMatch = /^VmRSS:\s+(\d+)\s+kB$/m.exec(status);
  if (!rssMatch) throw new Error(`VmRSS not found for pid ${pid}`);
  const rssBytes = Number(rssMatch[1]) * 1024;

  // Fields after the last ')' avoid spaces inside the comm field.
  const rest = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  const utime = Number(rest[11]);
  const stime = Number(rest[12]);
  return { rssBytes, cpuTicks: utime + stime };
}

test("the home screen is usable in under a second on the first visit", async ({
  page,
  server,
  texts,
}) => {
  await server.claim(page);
  const start = performance.now();
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();
  const elapsed = performance.now() - start;
  console.log(`Home screen usable: ${Math.round(elapsed)} ms`);
  expect(elapsed).toBeLessThan(1000);
});

test("a key press responds in under 100 ms", async ({ page, server, texts }) => {
  await server.claim(page);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: texts.homeFine })).toBeVisible();

  // Match header.tsx: shortcut modifier comes from the page's user agent, not the host OS.
  const mod = (await page.evaluate(() => /Mac|iPhone|iPad/.test(navigator.userAgent)))
    ? "Meta"
    : "Control";

  // Open and close the search dialog once so lazy code is loaded before timing an interaction.
  await page.keyboard.press(`${mod}+k`);
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await expect(page.getByRole("combobox")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();

  // Measure the real keyboard event inside the page (keydown -> painted dialog) without RPC overhead.
  const pending = page.evaluate(
    () =>
      new Promise<number>((resolve, reject) => {
        const timeout = setTimeout(() => {
          cleanup();
          reject(new Error("dialog did not open within 5s"));
        }, 5000);
        let started = 0;
        const observer = new MutationObserver(() => {
          if (started > 0 && document.querySelector('[role="dialog"]')) {
            cleanup();
            requestAnimationFrame(() =>
              requestAnimationFrame(() => resolve(performance.now() - started)),
            );
          }
        });
        const onKey = (e: KeyboardEvent) => {
          if (e.key.toLowerCase() === "k" && (e.ctrlKey || e.metaKey)) {
            started = performance.now();
          }
        };
        const cleanup = () => {
          clearTimeout(timeout);
          observer.disconnect();
          window.removeEventListener("keydown", onKey, true);
        };
        window.addEventListener("keydown", onKey, true);
        observer.observe(document.body, { childList: true, subtree: true });
      }),
  );

  await page.keyboard.press(`${mod}+k`);
  const duration = await pending;
  console.log(`Command palette key response: ${duration.toFixed(1)} ms`);
  expect(duration).toBeLessThan(100);
});

test("all three programs stay under 100 MB and 1% CPU when idle", async ({ server }, testInfo) => {
  test.skip(
    testInfo.project.name !== "laptop, English, light",
    "server resource check is independent of browser viewport",
  );
  await server.startFileWorker();

  // Run a real setup and sign-in first so Argon2id memory release is also verified.
  const setup = await fetch(`${server.url}/api/v1/setup`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ code: server.code, ...server.owner }),
  });
  expect(setup.ok).toBe(true);
  const signIn = await fetch(`${server.url}/api/v1/session`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ...server.owner, want_token: true }),
  });
  expect(signIn.ok).toBe(true);

  const procs = server.pids();
  expect(procs.map((p) => p.name)).toEqual(["acasad", "acasa-hostd", "acasa-filed"]);

  // Let startup, auth, and debounced Argon2id memory release settle before measuring idle use.
  await new Promise((r) => setTimeout(r, 1500));
  const before = await Promise.all(procs.map((p) => readProcessStats(p.pid)));
  const t0 = performance.now();
  await new Promise((r) => setTimeout(r, 5000));
  const after = await Promise.all(procs.map((p) => readProcessStats(p.pid)));
  const elapsedSeconds = (performance.now() - t0) / 1000;

  const totalRssBytes = after.reduce((sum, s) => sum + s.rssBytes, 0);
  const deltaTicks = after.reduce(
    (sum, s, i) => sum + (s.cpuTicks - (before[i]?.cpuTicks ?? 0)),
    0,
  );
  const cpuPercent = (deltaTicks / ticksPerSecond / elapsedSeconds) * 100;
  const breakdown = procs
    .map((p, i) => {
      const rssMB = ((after[i]?.rssBytes ?? 0) / 1_000_000).toFixed(1);
      const ticks = (after[i]?.cpuTicks ?? 0) - (before[i]?.cpuTicks ?? 0);
      return `${p.name}=${rssMB}MB/${ticks}ticks`;
    })
    .join(", ");

  console.log(
    `Idle resources: ${(totalRssBytes / 1_000_000).toFixed(1)} MB RSS, ${cpuPercent.toFixed(2)}% CPU (${breakdown})`,
  );
  expect(totalRssBytes).toBeLessThan(100_000_000);
  expect(cpuPercent).toBeLessThan(1.0);
});
