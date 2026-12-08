// Shared Playwright fixtures: a per-test Hermelien server (see server.ts),
// used as the baseURL.

import { test as base, expect, type BrowserContext, type Page, type WebSocketRoute } from "@playwright/test";
import { startServer, type RunningServer, type ServerOptions } from "./server";

export const test = base.extend<{ serverOptions: ServerOptions; server: RunningServer }>({
  serverOptions: [{}, { option: true }],
  server: async ({ serverOptions }, use, testInfo) => {
    const s = await startServer(serverOptions);
    await use(s);
    await s.stop();
    if (testInfo.status !== testInfo.expectedStatus) {
      await testInfo.attach("server.log", { body: s.log(), contentType: "text/plain" });
    }
  },
  baseURL: async ({ server }, use) => {
    await use(server.url);
  },
});

export { expect };

export const composer = (page: Page) => page.locator("[data-composer] textarea");
export const sendButton = (page: Page) => page.locator("[data-composer] button[type=submit]");
export const bubbles = (page: Page) => page.locator("main.list .bubble");

/** Waits until the sync connection is online (the hello/sync round trip done). */
export async function waitOnline(page: Page): Promise<void> {
  await expect(page.locator(".status")).not.toHaveText(/Offline/);
  await page.waitForFunction(() => !!window.__hermelien);
}

/** Whether this engine registers service workers under Playwright. */
export async function hasServiceWorker(page: Page): Promise<boolean> {
  return page.evaluate(() => "serviceWorker" in navigator && !!navigator.serviceWorker);
}

/** Waits until the page is controlled by a service worker. */
export async function waitControlled(page: Page, timeout = 15_000): Promise<void> {
  await page.waitForFunction(() => !!navigator.serviceWorker?.controller, undefined, { timeout });
}

export interface Network {
  /** Takes the context offline (or back), including its sync WebSockets. */
  setOffline(offline: boolean): Promise<void>;
}

/**
 * context.setOffline() does not cut WebSockets in every engine (WebKit keeps
 * them open and even opens new ones), so the sync socket is routed too: while
 * offline, open sockets are closed and new ones fail to connect.
 */
export async function network(context: BrowserContext): Promise<Network> {
  let offline = false;
  const open = new Set<{ page: WebSocketRoute; server: WebSocketRoute }>();
  await context.routeWebSocket(/\/ws$/, (ws) => {
    if (offline) {
      ws.close({ code: 1011, reason: "offline" });
      return;
    }
    const server = ws.connectToServer();
    const pair = { page: ws, server };
    open.add(pair);
    ws.onClose(() => open.delete(pair));
    server.onClose(() => open.delete(pair));
  });
  return {
    async setOffline(v) {
      offline = v;
      await context.setOffline(v);
      if (v) {
        for (const p of [...open]) {
          open.delete(p);
          await p.server.close().catch(() => {});
          await p.page.close({ code: 1011, reason: "offline" }).catch(() => {});
        }
      }
    },
  };
}

/**
 * The fake gateway sends a whole reply at once. Pace server → client live
 * frames (8 every 10 ms) so a long reply streams in over seconds, frame after
 * frame, like a real one.
 */
export async function paceLive(page: Page): Promise<void> {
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
}
