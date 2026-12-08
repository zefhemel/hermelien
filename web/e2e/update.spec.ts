// App updates (spec: "App updates"; plan Task 13, U1–U12). Each test serves a
// "live" directory that deploy.ts swaps between builds a, b and c, and checks
// that the page's JS, its meta tag and the active service worker agree on the
// build ID.

import { spawn } from "node:child_process";
import type { Page } from "@playwright/test";
import {
  builds,
  cachedFiles,
  checkForUpdate,
  Deployment,
  loadedAssets,
  precacheManifest,
  setHidden,
  type BuildId,
} from "./deploy";
import { composer, expect, network, test as base, waitControlled } from "./fixtures";
import { freePort, WEB } from "./server";

const test = base.extend<{ deployment: Deployment }>({
  deployment: async ({}, use) => {
    const d = new Deployment();
    d.deploy("a");
    await use(d);
    d.cleanup();
  },
  serverOptions: async ({ deployment }, use) => {
    await use({ staticDir: deployment.live, seed: 200 });
  },
});

/** Counts top-level loads (first load included) and uncaught page errors. */
function watch(page: Page) {
  const w = { loads: 0, errors: [] as string[] };
  page.on("load", () => {
    if (page.url().startsWith("http")) w.loads++; // not Firefox's initial about:blank
  });
  page.on("pageerror", (e) => w.errors.push(String(e)));
  return w;
}

async function safeBuilds(page: Page) {
  try {
    return await builds(page);
  } catch {
    return null; // navigating
  }
}

async function expectBuild(page: Page, id: BuildId, timeout = 10_000) {
  await expect
    .poll(() => safeBuilds(page), { timeout, message: `page, meta and worker all on build ${id}` })
    .toEqual({ page: id, meta: id, worker: id });
}

/** Opens the app and waits until build a's worker controls it and the seeded chat is synced. */
async function openOnA(page: Page) {
  await page.goto("/");
  await waitControlled(page);
  await expectBuild(page, "a");
  await expect(page.locator('[data-id="seed:199"]')).toBeVisible();
}

const hasWaitingWorker = (page: Page) =>
  page.evaluate(async () => !!(await navigator.serviceWorker.getRegistration())?.waiting);

test.describe("app updates", () => {
  test("U1 first visit installs worker and precaches; offline reload serves same build", async ({ page, context }) => {
    const net = await network(context);
    const w = watch(page);
    await openOnA(page);
    const want = precacheManifest("a");
    await expect.poll(async () => (await cachedFiles(page)).paths.sort()).toEqual([...want].sort());
    expect((await cachedFiles(page)).indexBuilds).toEqual(["a"]);

    await net.setOffline(true);
    await page.reload();
    await expectBuild(page, "a");
    await expect(page.locator("main.list .list-content > [data-id]").last()).toBeVisible();
    expect(w.loads).toBe(2);
    expect(w.errors).toEqual([]);
  });

  test("U2 deploy then reopen lands on new build", async ({ context, deployment }) => {
    const first = await context.newPage();
    await openOnA(first);
    await first.close();

    deployment.deploy("b");
    const page = await context.newPage();
    const w = watch(page);
    const t0 = Date.now();
    await page.goto("/");
    await expectBuild(page, "b", 5_000);
    expect(Date.now() - t0).toBeLessThan(5_000);
    expect(w.loads).toBeLessThanOrEqual(2); // at most one reload
    expect(w.errors).toEqual([]);
  });

  test("U3 no reload while typing; update applies on hide and keeps draft and scroll", async ({ page, deployment }) => {
    const w = watch(page);
    await openOnA(page);
    const list = page.locator("main.list");
    await expect(page.locator('[data-id="seed:199"]')).toBeVisible();
    // The cached chat is painted at the bottom (not only in the DOM).
    await expect
      .poll(() => list.evaluate((el) => Math.abs(el.scrollHeight - el.clientHeight - el.scrollTop) <= 2 && el.scrollTop > 0))
      .toBe(true);
    // Scroll up a bit (the user reading back), then type a draft.
    await list.hover();
    await page.mouse.wheel(0, -1500);
    await page.waitForTimeout(300);
    const anchorBefore = await anchorAtBottom(page);
    expect(anchorBefore.id).not.toBe("seed:199");
    await composer(page).click();
    await page.keyboard.type("half-written thought");

    deployment.deploy("b");
    await checkForUpdate(page); // the app's periodic / foreground check
    await expect.poll(() => hasWaitingWorker(page)).toBe(true);
    await page.waitForTimeout(10_000);
    await expectBuild(page, "a");
    expect(w.loads).toBe(1);
    await expect(composer(page)).toHaveValue("half-written thought");

    // To the background: the update applies, then the page comes back on b.
    await setHidden(page, true);
    await expectBuild(page, "b");
    expect(w.loads).toBe(2);
    await expect(composer(page)).toHaveValue("half-written thought");
    // The same message at the same place (subpixel rounding aside).
    await expect
      .poll(async () => {
        const a = await anchorAtBottom(page);
        return a.id === anchorBefore.id && Math.abs(a.offset - anchorBefore.offset) <= 1;
      })
      .toBe(true);
    expect(w.errors).toEqual([]);
  });

  test("U4 never mixes builds", async ({ context, deployment }) => {
    const first = await context.newPage();
    await openOnA(first);
    await first.close();
    deployment.deploy("b");
    const page = await context.newPage();
    await page.goto("/");
    await expectBuild(page, "b");
    await expect(page.locator("main.list .list-content > [data-id]").last()).toBeVisible();
    const assets = await loadedAssets(page);
    expect(assets.length).toBeGreaterThan(0);
    const b = new Set(precacheManifest("b"));
    expect(assets.filter((u) => !b.has(u))).toEqual([]);
  });

  test("U5 old caches removed", async ({ context, deployment }) => {
    const first = await context.newPage();
    await openOnA(first);
    await first.close();
    deployment.deploy("b");
    const page = await context.newPage();
    await page.goto("/");
    await expectBuild(page, "b");
    const want = precacheManifest("b");
    await expect.poll(async () => (await cachedFiles(page)).paths.sort()).toEqual([...want].sort());
    expect((await cachedFiles(page)).indexBuilds).toEqual(["b"]);
    const onlyA = precacheManifest("a").filter((u) => !want.includes(u));
    expect(onlyA.length).toBeGreaterThan(0); // a and b really differ
  });

  test("U6 offline after update serves new build", async ({ context, deployment }) => {
    const net = await network(context);
    const first = await context.newPage();
    await openOnA(first);
    await first.close();
    deployment.deploy("b");
    const page = await context.newPage();
    await page.goto("/");
    await expectBuild(page, "b");
    await net.setOffline(true);
    await page.reload();
    await expectBuild(page, "b");
    await expect(page.locator("main.list .list-content > [data-id]").last()).toBeVisible();
  });

  test("U7 two tabs both move to new build without errors", async ({ context, deployment }) => {
    const p1 = await context.newPage();
    const p2 = await context.newPage();
    const w1 = watch(p1);
    const w2 = watch(p2);
    await openOnA(p1);
    await openOnA(p2);
    await p1.waitForTimeout(3_500); // past the fresh-launch window: the idle path applies it
    deployment.deploy("b");
    await checkForUpdate(p1);
    await expectBuild(p1, "b", 15_000);
    await expectBuild(p2, "b", 15_000);
    expect(w1.loads).toBe(2);
    expect(w2.loads).toBe(2);
    expect([...w1.errors, ...w2.errors]).toEqual([]);
  });

  test("U8 stale chunk recovers with one reload", async ({ context, deployment }) => {
    const net = await network(context);
    const p1 = await context.newPage();
    const w1 = watch(p1);
    await openOnA(p1);
    // Typing: the page must not reload for the update on its own.
    await composer(p1).click();
    await p1.keyboard.type("draft");

    // a's lazy chunk does not exist in b (it carries the build ID).
    const lazyA = precacheManifest("a").find((u) => /assets\/LoginView-.*\.js$/.test(u))!;
    expect(precacheManifest("b")).not.toContain(lazyA);
    deployment.deploy("b"); // a's chunks are gone from the server
    const p2 = await context.newPage();
    await p2.goto("/"); // fresh launch: activates b right away
    await expectBuild(p2, "b");
    await p1.waitForTimeout(1_000);
    expect(w1.loads).toBe(1);

    // p1 still runs a and now lazily loads one of a's chunks: the login
    // form, once the server answers 401 (the version check after a reconnect).
    // Precaching a also put its chunks in the HTTP cache, which would still
    // serve this one; a browser whose HTTP cache lost it gets the server's 404.
    await context.route(`**/${lazyA}`, (r) => r.fulfill({ status: 404, body: "Not found" }));
    await p1.route("**/api/version", (r) => r.fulfill({ status: 401, body: "" }));
    await net.setOffline(true);
    await net.setOffline(false);
    await expectBuild(p1, "b", 20_000);
    expect(w1.loads).toBe(2); // exactly one reload
    await p1.waitForTimeout(2_000);
    expect(w1.loads).toBe(2); // and no loop
    await expect(p1.locator("#load-error")).toHaveCount(0);
  });

  test("U9 rapid deploys a to b to c end on c", async ({ page, deployment }) => {
    const w = watch(page);
    await openOnA(page);
    deployment.deploy("b");
    await checkForUpdate(page);
    deployment.deploy("c");
    await checkForUpdate(page).catch(() => {});
    await expectBuild(page, "c", 20_000);
    expect(w.loads).toBeLessThanOrEqual(3);
    await page.waitForTimeout(2_000);
    await expectBuild(page, "c");
    expect(w.loads).toBeLessThanOrEqual(3);
    expect(w.errors).toEqual([]);
  });

  test("U10 broken deploy keeps working build", async ({ page, context, deployment }) => {
    const net = await network(context);
    const w = watch(page);
    await openOnA(page);
    deployment.deployBroken("b");
    await checkForUpdate(page);
    await page.waitForTimeout(3_000);
    await expectBuild(page, "a");
    expect(await hasWaitingWorker(page)).toBe(false);
    expect(w.loads).toBe(1);

    await page.reload();
    await expectBuild(page, "a");
    await page.waitForTimeout(3_000);
    expect(w.loads).toBe(2); // no loop

    await net.setOffline(true);
    await page.reload();
    await expectBuild(page, "a");
    await expect(page.locator("main.list .list-content > [data-id]").last()).toBeVisible();
    expect(w.errors).toEqual([]);
  });

  test("U11 kill switch unregisters and app loads from network", async ({ page, deployment }) => {
    const w = watch(page);
    await openOnA(page);
    deployment.deployKillSwitch("a");
    await checkForUpdate(page);
    await expect.poll(() => w.loads, { timeout: 15_000 }).toBeGreaterThanOrEqual(2);
    await expect
      .poll(
        () =>
          page
            .evaluate(async () => ({
              controlled: !!navigator.serviceWorker.controller,
              registrations: (await navigator.serviceWorker.getRegistrations()).length,
              caches: (await caches.keys()).length,
            }))
            .catch(() => null),
        { timeout: 15_000 },
      )
      .toEqual({ controlled: false, registrations: 0, caches: 0 });
    expect(await builds(page)).toEqual({ page: "a", meta: "a", worker: null });
    await expect(page.locator("main.list .list-content > [data-id]").last()).toBeVisible();
    // No reload loop. Firefox loads once more: the app's own reload on
    // controllerchange is caught by the still-activating kill switch, which
    // then navigates that page too (sw-reset.js).
    const settled = w.loads;
    expect(settled).toBeLessThanOrEqual(3);
    await page.waitForTimeout(2_000);
    expect(w.loads).toBe(settled);
  });

  test("U12 dev server registers no worker", async ({ page }) => {
    const port = await freePort();
    const dev = spawn(`${WEB}/node_modules/.bin/vite`, ["--port", String(port), "--strictPort", "--host", "127.0.0.1"], {
      cwd: WEB,
      stdio: "ignore",
    });
    try {
      const url = `http://127.0.0.1:${port}/`;
      await expect.poll(() => fetch(url).then((r) => r.status).catch(() => 0), { timeout: 30_000 }).toBe(200);
      await page.goto(url);
      await expect(page.locator("[data-composer] textarea")).toBeVisible();
      await page.waitForFunction(() => !!window.__hermelien);
      await page.waitForTimeout(2_000);
      const regs = await page.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).length);
      expect(regs).toBe(0);
      expect(await page.evaluate(() => !!navigator.serviceWorker.controller)).toBe(false);
    } finally {
      dev.kill("SIGTERM");
    }
  });
});

/** The message row crossing the list's bottom edge and how far below that edge its bottom is. */
async function anchorAtBottom(page: Page): Promise<{ id: string; offset: number }> {
  return page.evaluate(() => {
    const list = document.querySelector<HTMLElement>("main.list")!;
    const lr = list.getBoundingClientRect();
    const cs = getComputedStyle(list);
    const bottom = lr.bottom - parseFloat(cs.paddingBottom || "0");
    const rows = [...list.querySelectorAll<HTMLElement>(".list-content > [data-id]")];
    for (let i = rows.length - 1; i >= 0; i--) {
      const r = rows[i].getBoundingClientRect();
      if (r.top < bottom) return { id: rows[i].dataset.id!, offset: Math.round(r.bottom - bottom) };
    }
    return { id: "", offset: 0 };
  });
}
