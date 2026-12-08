// Mobile WebKit (iPhone 15 profile): the document never scrolls, and the
// composer stays flush with the bottom of the visual viewport when it shrinks
// (a stand-in for the software keyboard, which Playwright cannot show; the iOS
// Simulator QA in qa/ios covers the real keyboard).

import type { Page } from "@playwright/test";
import { composer, expect, sendButton, test, waitOnline } from "./fixtures";

async function composerGap(page: Page): Promise<number> {
  return page.evaluate(() => {
    const vv = window.visualViewport;
    const bottom = vv ? vv.offsetTop + vv.height : window.innerHeight;
    return bottom - document.querySelector("[data-composer]")!.getBoundingClientRect().bottom;
  });
}

test.describe("keyboard", () => {
  test("focus does not scroll document", async ({ page, server }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await page.waitForFunction(() => !!window.__qa);
    await page.evaluate(() => window.__qa!.setScenario("kb-focus"));
    await composer(page).tap();
    await expect(composer(page)).toBeFocused();
    await page.keyboard.type("hello");
    await page.waitForTimeout(300);
    const y = await page.evaluate(() => ({
      scrollY: window.scrollY,
      top: document.scrollingElement?.scrollTop ?? 0,
      vvTop: window.visualViewport?.offsetTop ?? 0,
    }));
    expect(y).toEqual({ scrollY: 0, top: 0, vvTop: 0 });
    expect(Math.abs(await composerGap(page))).toBeLessThanOrEqual(1);
    await page.evaluate(() => window.__qa!.flush());
    const s = await server.summary("kb-focus");
    expect(s?.maxScrollY).toBe(0);
    expect(s?.maxGapPx).toBeLessThanOrEqual(1);
  });

  test("composer stays at bottom after resize", async ({ page, server }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await composer(page).fill("ping");
    await sendButton(page).tap();
    const pong = page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ });
    await expect(pong).toBeVisible();
    await page.waitForFunction(() => !!window.__qa);
    await page.evaluate(() => window.__qa!.setScenario("kb-resize"));
    await composer(page).tap();

    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.width, height: 400 });
    await page.waitForTimeout(300);
    expect(Math.abs(await composerGap(page))).toBeLessThanOrEqual(1);
    await expect(composer(page)).toBeInViewport({ ratio: 1 });
    await expect(page.locator("header.header")).toBeInViewport({ ratio: 1 });
    // At the bottom before, so the last message stays visible.
    await expect(pong).toBeInViewport({ ratio: 1 });

    // And back: no phantom space left.
    await page.setViewportSize(size);
    await page.waitForTimeout(300);
    expect(Math.abs(await composerGap(page))).toBeLessThanOrEqual(1);
    await expect(pong).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => window.scrollY)).toBe(0);

    await page.evaluate(() => window.__qa!.flush());
    const s = await server.summary("kb-resize");
    expect(s?.maxGapPx).toBeLessThanOrEqual(1);
    expect(s?.maxScrollY).toBe(0);
    expect(s?.unexpectedJumps).toBe(0);
  });
});
