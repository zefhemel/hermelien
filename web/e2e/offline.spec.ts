import { bubbles, composer, expect, network, sendButton, test, waitControlled, waitOnline } from "./fixtures";
import type { Page } from "@playwright/test";

const pong = (page: Page) => page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ });
const ping = (page: Page) => page.locator(".bubble-user", { hasText: /^ping$/ });

/** ms from DOMContentLoaded to the first laid-out messages (MessageList's performance mark). */
async function dclToMessages(page: Page): Promise<number> {
  const h = await page.waitForFunction(() => {
    const mark = performance.getEntriesByName("hermelien:first-messages")[0];
    const nav = performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming | undefined;
    if (!mark || !nav || !nav.domContentLoadedEventStart) return null;
    return mark.startTime - nav.domContentLoadedEventStart;
  });
  return (await h.jsonValue()) as number;
}

test.describe("offline", () => {
  test("cached launch renders messages offline", async ({ page, context }) => {
    const net = await network(context);
    await page.goto("/");
    await waitOnline(page);
    await composer(page).fill("ping");
    await sendButton(page).click();
    await expect(pong(page)).toBeVisible();
    await waitControlled(page);

    await net.setOffline(true);
    await page.reload();
    await expect(ping(page)).toBeVisible();
    await expect(pong(page)).toBeVisible();
    await expect(page.locator(".status")).toHaveText(/Offline/);
    const ms = await dclToMessages(page);
    test.info().annotations.push({ type: "dcl-to-messages-ms", description: ms.toFixed(1) });
    expect(ms).toBeLessThan(300);
  });

  test("compose offline then reconnect sends once", async ({ page, context, browser, server }) => {
    const net = await network(context);
    await page.goto("/");
    await waitOnline(page);
    await waitControlled(page);

    await net.setOffline(true);
    await expect(page.locator(".status")).toHaveText(/Offline/);
    await composer(page).fill("ping");
    await sendButton(page).click();
    await expect(ping(page)).toHaveClass(/is-sending/);
    // Still queued a while later: nothing reached the server.
    await page.waitForTimeout(1000);
    await expect(ping(page)).toHaveClass(/is-sending/);

    await net.setOffline(false);
    await expect(pong(page)).toBeVisible({ timeout: 20_000 });
    await expect(ping(page)).toHaveCount(1);
    await expect(ping(page)).not.toHaveClass(/is-sending/);
    await expect(pong(page)).toHaveCount(1);

    // The server journaled it once: a fresh client sees one copy.
    const other = await browser.newContext();
    try {
      const p2 = await other.newPage();
      await p2.goto(server.url);
      await expect(pong(p2)).toBeVisible();
      await expect(ping(p2)).toHaveCount(1);
      await expect(bubbles(p2)).toHaveCount(2);
    } finally {
      await other.close();
    }
    // And after a reload this client still has exactly one.
    await page.reload();
    await expect(pong(page)).toBeVisible();
    await expect(ping(page)).toHaveCount(1);
  });
});
