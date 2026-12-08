// Performance budgets (spec: "Client performance strategy"), measured with the
// QA instrumentation (src/qa/metrics.ts → /debug/metrics/summary). Chromium
// only: long tasks are reported by Chromium's PerformanceObserver alone, and
// CPU throttling needs CDP.

import path from "node:path";
import type { Page } from "@playwright/test";
import { composer, expect, sendButton, test, waitOnline } from "./fixtures";
import { FIXTURES, type RunningServer } from "./server";

const SEED = 10_000;
const STREAM_CHARS = 20_000;
const WARM_LAUNCH_MS = 300;

test.use({ serverOptions: { recordings: [path.join(FIXTURES, "long20k.jsonl")], seed: SEED } });

/** Loads the app in QA mode and waits until the whole seeded chat is synced and painted. */
async function loadSeeded(page: Page): Promise<void> {
  await page.goto("/?qa=1");
  await waitOnline(page);
  await expect(page.locator(`[data-id="seed:${SEED - 1}"]`)).toBeVisible({ timeout: 30_000 });
  await page.waitForFunction(() => !!window.__qa);
  // Let the sync's IndexedDB writes and the first measurements settle.
  await page.waitForTimeout(500);
}

async function runScenario(page: Page, server: RunningServer, name: string, body: () => Promise<void>) {
  await page.evaluate((n) => window.__qa!.setScenario(n), name);
  await body();
  await page.evaluate(() => window.__qa!.flush());
  const s = await server.summary(name);
  expect(s, `no samples for ${name}`).toBeDefined();
  test.info().annotations.push({ type: name, description: JSON.stringify(s) });
  return s!;
}

/** The instrumentation really sees long tasks here (a passing budget is not a blind spot). */
async function calibrate(page: Page, server: RunningServer) {
  const s = await runScenario(page, server, `calibrate-${test.info().title}`, async () => {
    // A page task (not the CDP evaluation itself, which is not a long task).
    await page.evaluate(() =>
      setTimeout(() => {
        const end = performance.now() + 120;
        while (performance.now() < end) {
          // busy
        }
      }, 0),
    );
    await page.waitForTimeout(300);
  });
  expect(s.longTasks, "the long-task observer works").toBeGreaterThanOrEqual(1);
}

test.describe("perf", () => {
  test("scroll 10k messages has no long task over 50ms", async ({ page, server }) => {
    await loadSeeded(page);
    await calibrate(page, server);
    // All of the seeded chat is in the list (virtualized), not just a window.
    const height = await page.locator("main.list").evaluate((el) => el.scrollHeight);
    expect(height).toBeGreaterThan(SEED * 40);
    const box = (await page.locator("main.list").boundingBox())!;
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    const firstBefore = await page.locator("main.list .list-content > [data-id]").first().getAttribute("data-id");
    const s = await runScenario(page, server, "perf-scroll-10k", async () => {
      for (let i = 0; i < 20; i++) {
        await page.mouse.wheel(0, -4000);
        await page.waitForTimeout(120);
      }
      await page.waitForTimeout(500);
    });
    // It really scrolled through the list.
    const firstAfter = await page.locator("main.list .list-content > [data-id]").first().getAttribute("data-id");
    expect(firstAfter).not.toBe(firstBefore);
    expect(s.longTasks).toBe(0);
  });

  test("streaming 20k chars stays within long-task budget", async ({ page, server }) => {
    // The fake gateway sends the whole reply at once. Pace server → client
    // frames like a real stream (~5 s for the reply), so the bubble re-renders
    // its growing markdown frame after frame.
    await page.routeWebSocket(/\/ws$/, (ws) => {
      const server = ws.connectToServer();
      const queue: (string | Buffer)[] = [];
      let timer: ReturnType<typeof setInterval> | undefined;
      const pump = () => {
        for (let i = 0; i < 8 && queue.length > 0; i++) ws.send(queue.shift()!);
        if (queue.length === 0) {
          clearInterval(timer);
          timer = undefined;
        }
      };
      server.onMessage((m) => {
        const live = typeof m === "string" && m.startsWith('{"t":"live"');
        if (!live && queue.length === 0) {
          ws.send(m);
          return;
        }
        queue.push(m);
        timer ??= setInterval(pump, 10);
      });
      ws.onMessage((m) => server.send(m));
    });
    await loadSeeded(page);
    await calibrate(page, server);
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 });
    try {
      const s = await runScenario(page, server, "perf-stream-20k", async () => {
        await composer(page).fill("Write about otters");
        await sendButton(page).click();
        const reply = page.locator(".bubble-agent", { hasText: "Otters: Playful Predators" });
        await expect(reply).toHaveClass(/is-streaming/);
        await expect(reply).toHaveClass(/is-complete/, { timeout: 45_000 });
        const len = await reply.evaluate((el) => el.textContent!.length);
        expect(len).toBeGreaterThan(STREAM_CHARS * 0.9); // markdown drops some syntax characters
        await page.waitForTimeout(500);
      });
      expect(s.longTasks).toBe(0);
    } finally {
      await cdp.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    }
  });

  test("warm launch paints cached chat under 300ms", async ({ page }) => {
    await loadSeeded(page);
    // Warm: the service worker controls the page and the chat is in IndexedDB.
    await page.waitForFunction(() => !!navigator.serviceWorker?.controller);
    // The newest message must really be on screen, inside the list's
    // viewport (a row rendered below an empty spacer at scrollTop 0 is in the
    // DOM and "visible" to Playwright, but the user sees a blank list).
    // Sampled every frame from navigation on.
    await page.addInitScript((id) => {
      const w = window as unknown as { __newestOnScreenAt?: number };
      const tick = () => {
        const row = document.querySelector(`[data-id="${id}"]`);
        const list = document.querySelector("main.list");
        if (row && list) {
          const r = row.getBoundingClientRect();
          const l = list.getBoundingClientRect();
          if (r.height > 0 && r.bottom > l.top + 1 && r.top < l.bottom - 1) {
            w.__newestOnScreenAt = performance.now();
            return;
          }
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    }, `seed:${SEED - 1}`);
    const samples: number[] = [];
    const onScreen: number[] = [];
    for (let i = 0; i < 3; i++) {
      await page.reload();
      const h = await page.waitForFunction(() => {
        const m = performance.getEntriesByName("hermelien:first-messages")[0];
        return m ? m.startTime : null;
      });
      samples.push((await h.jsonValue()) as number);
      const v = await page.waitForFunction(
        () => (window as unknown as { __newestOnScreenAt?: number }).__newestOnScreenAt ?? null,
      );
      onScreen.push((await v.jsonValue()) as number);
      await expect(page.locator(`[data-id="seed:${SEED - 1}"]`)).toBeVisible();
    }
    test.info().annotations.push({ type: "warm-launch-ms", description: samples.map((x) => x.toFixed(1)).join(", ") });
    test.info().annotations.push({ type: "newest-on-screen-ms", description: onScreen.map((x) => x.toFixed(1)).join(", ") });
    expect(Math.max(...samples)).toBeLessThan(WARM_LAUNCH_MS);
    expect(Math.max(...onScreen)).toBeLessThan(WARM_LAUNCH_MS);
  });
});
