// Mobile WebKit (iPhone 15 profile): the document never scrolls, and the
// composer stays flush with the bottom of the visual viewport when it shrinks
// (a stand-in for the software keyboard, which Playwright cannot show; the iOS
// Simulator QA in qa/ios covers the real keyboard).

import path from "node:path";
import type { Page } from "@playwright/test";
import { composer, expect, paceLive, sendButton, test, waitOnline } from "./fixtures";
import { FIXTURES } from "./server";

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

  // S12 (standalone, landscape, keyboard open): the visual viewport leaves the
  // list less height than its own header padding. The list must still end at
  // the composer, not spill over it.
  test("messages never paint over the composer when there is no room", async ({ page }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await composer(page).fill("ping");
    await sendButton(page).tap();
    await expect(page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ })).toBeVisible();
    await composer(page).tap();

    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.height, height: 110 });
    await page.waitForTimeout(300);
    const hit = await page.evaluate(() => {
      const ta = document.querySelector("[data-composer]")!.getBoundingClientRect();
      const el = document.elementFromPoint(ta.left + 20, ta.top + ta.height / 2);
      return el?.closest(".composer") ? "composer" : (el?.className ?? "none");
    });
    expect(hit).toBe("composer");
    await page.setViewportSize(size);
  });
});

test.describe("keyboard close", () => {
  test.use({ serverOptions: { seed: 200 } });

  // S3 (standalone, small iPhone): a tap outside closes the keyboard. The
  // list grows and the browser clamps its scrollTop while the finger is still
  // down; that clamp is layout, not the user scrolling, so the list stays
  // pinned to the bottom.
  test("closing the keyboard with a tap keeps the list at the bottom", async ({ page }) => {
    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.width, height: 400 });
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport({ timeout: 30_000 });
    await page.waitForTimeout(500);

    const list = await page.locator("main.list").boundingBox();
    await page.mouse.move(list!.x + 40, list!.y + list!.height / 2);
    await page.mouse.down();
    await page.setViewportSize(size);
    await page.waitForTimeout(100);
    await page.mouse.up();
    await page.waitForTimeout(500);

    const off = await page.evaluate(() => {
      const el = document.querySelector<HTMLElement>("main.list")!;
      return Math.round(el.scrollHeight - el.clientHeight - el.scrollTop);
    });
    expect(off).toBeLessThanOrEqual(1);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport();
    await expect(page.locator(".jump.is-visible")).toHaveCount(0);
  });

  // S20 (Safari): a flick dismisses the keyboard, and iOS resizes the visual
  // viewport late, while the finger or its momentum is still scrolling. A
  // scrollTop write then is overwritten by the scroll on the next frame, so
  // the list shows one frame 300 px off. The resize must be absorbed as a
  // deviation and folded into scrollTop once the scroll comes to rest.
  // (Headless WebKit cannot hold momentum timing, so a finger stays down.)
  test("a viewport resize while the user scrolls does not write scrollTop", async ({ page }) => {
    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.width, height: size.height - 330 });
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport({ timeout: 30_000 });
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
      list.scrollTop = list.scrollHeight / 2;
    });
    await page.waitForTimeout(1500);
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      const desc = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop")!;
      const w = window as unknown as { __appWrites: number[]; __mine: boolean; __done: Promise<void> };
      w.__appWrites = [];
      w.__mine = false;
      Object.defineProperty(list, "scrollTop", {
        configurable: true,
        get() {
          return desc.get!.call(this);
        },
        set(v: number) {
          if (!w.__mine) w.__appWrites.push(performance.now());
          desc.set!.call(this, v);
        },
      });
      list.dispatchEvent(new Event("touchstart"));
      w.__done = (async () => {
        for (let i = 0; i < 30; i++) {
          w.__mine = true;
          list.scrollTop = list.scrollTop - 12;
          w.__mine = false;
          await new Promise((r) => setTimeout(r, 16));
        }
      })();
    });
    await page.waitForTimeout(250);
    await page.setViewportSize(size);
    const res = await page.evaluate(async () => {
      const w = window as unknown as { __appWrites: number[]; __done: Promise<void> };
      await w.__done;
      const during = w.__appWrites.length;
      document.querySelector<HTMLElement>("main.list")!.dispatchEvent(new Event("touchend"));
      await new Promise((r) => setTimeout(r, 800));
      const content = document.querySelector<HTMLElement>("main.list .list-content");
      return { during, after: w.__appWrites.length - during, transform: content?.style.transform ?? "" };
    });
    expect(res.during).toBe(0);
    // At rest, the deviation is folded into scrollTop.
    expect(res.after).toBeGreaterThan(0);
    expect(res.transform).toBe("");
  });
});

test.describe("rotation", () => {
  test.use({ serverOptions: { seed: 200 } });

  // S21: rotating mid-chat re-wraps every row. The row at the bottom of the
  // list stays put through the resize, with no frame painted at estimated
  // heights (rows measured at the new width, then thrown away).
  test("rotating mid-chat keeps the bottom row in place", async ({ page, server }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeVisible({ timeout: 30_000 });
    await page.waitForFunction(() => !!window.__qa);
    await page.waitForTimeout(500);
    // Scroll to the middle as the user would (a wheel marks the input).
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
      list.scrollTop = list.scrollHeight / 2;
    });
    await page.waitForTimeout(1500);
    const bottomRow = () =>
      page.evaluate(() => {
        const list = document.querySelector<HTMLElement>("main.list")!;
        const bottom = list.getBoundingClientRect().bottom;
        const rows = [...list.querySelectorAll<HTMLElement>(":scope > .list-content > [data-id]")];
        const row = rows.reverse().find((r) => r.getBoundingClientRect().top < bottom)!;
        return { id: row.dataset.id!, off: Math.round(row.getBoundingClientRect().bottom - bottom) };
      });
    const before = await bottomRow();
    await page.evaluate(() => window.__qa!.setScenario("rotate"));

    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.height, height: size.width });
    await page.waitForTimeout(800);
    expect((await bottomRow()).id).toBe(before.id);
    await page.setViewportSize(size);
    await page.waitForTimeout(800);
    const after = await bottomRow();
    expect(after.id).toBe(before.id);
    expect(Math.abs(after.off - before.off)).toBeLessThanOrEqual(1);

    await page.evaluate(() => window.__qa!.flush());
    const s = await server.summary("rotate");
    expect(s?.unexpectedJumps).toBe(0);
  });

  // S21 on iPhone: the row at the bottom shows only its top few lines, and
  // re-wrapped to the landscape width it is short enough to fall below the
  // list. The row the user then sees at the bottom must stay put when they
  // rotate back, not the one that was there before the first rotation.
  test("rotating back keeps the bottom row the user saw in landscape", async ({ page, server }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeVisible({ timeout: 30_000 });
    await page.waitForFunction(() => !!window.__qa);
    await page.waitForTimeout(500);
    // A tall reply mid-chat, scrolled so only its top 20 px show.
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
      list.scrollTop = list.scrollHeight / 2;
    });
    await page.waitForTimeout(500);
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      const rows = [...list.querySelectorAll<HTMLElement>(":scope > .list-content > [data-id]")];
      const lb = list.getBoundingClientRect().bottom;
      const tall = rows
        // Prose re-wraps (code blocks don't): a long reply shrinks the most.
        .filter((r) => Math.abs(r.getBoundingClientRect().top - lb) < list.clientHeight && /^\s*Reply/.test(r.textContent ?? ""))
        .sort((a, b) => b.getBoundingClientRect().height - a.getBoundingClientRect().height)[0];
      list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
      list.scrollTop += tall.getBoundingClientRect().top + 20 - lb;
    });
    await page.waitForTimeout(1500);
    const bottomRow = () =>
      page.evaluate(() => {
        const list = document.querySelector<HTMLElement>("main.list")!;
        const bottom = list.getBoundingClientRect().bottom;
        const rows = [...list.querySelectorAll<HTMLElement>(":scope > .list-content > [data-id]")];
        const row = rows.reverse().find((r) => r.getBoundingClientRect().top < bottom)!;
        return { id: row.dataset.id!, off: Math.round(row.getBoundingClientRect().bottom - bottom) };
      });
    await page.evaluate(() => window.__qa!.setScenario("rotate-short"));

    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.height, height: size.width });
    await page.waitForTimeout(800);
    const landscape = await bottomRow();
    await page.setViewportSize(size);
    await page.waitForTimeout(800);
    const after = await bottomRow();
    expect(after.id).toBe(landscape.id);
    expect(Math.abs(after.off - landscape.off)).toBeLessThanOrEqual(1);

    await page.evaluate(() => window.__qa!.flush());
    const s = await server.summary("rotate-short");
    expect(s?.unexpectedJumps).toBe(0);
  });

  // S21 on iOS: after a rotation the background measurer re-measures the
  // rows above the viewport, and each slice moves scrollTop to keep the
  // anchor. iOS scrolls asynchronously: a write made before the previous one
  // has round-tripped is undone by its echo, and that frame paints the old
  // position (a ~100-500 px bounce). Writes must be spaced out.
  test("re-measuring after a rotation never writes scrollTop in quick succession", async ({ page }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeVisible({ timeout: 30_000 });
    await page.waitForTimeout(500);
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
      list.scrollTop = list.scrollHeight / 2;
    });
    await page.waitForTimeout(1500);
    await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      const desc = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop")!;
      const w = window as unknown as { __writes: number[] };
      w.__writes = [];
      Object.defineProperty(list, "scrollTop", {
        configurable: true,
        get() {
          return desc.get!.call(this);
        },
        set(v: number) {
          w.__writes.push(performance.now());
          desc.set!.call(this, v);
        },
      });
    });
    const size = page.viewportSize()!;
    await page.setViewportSize({ width: size.height, height: size.width });
    await page.waitForTimeout(2500);
    const writes = await page.evaluate(() => (window as unknown as { __writes: number[] }).__writes);
    expect(writes.length).toBeGreaterThan(1);
    const gaps = writes.slice(1).map((t, i) => Math.round(t - writes[i]));
    expect(Math.min(...gaps)).toBeGreaterThanOrEqual(50);
    await page.setViewportSize(size);
  });
});

test.describe("streaming", () => {
  test.use({ serverOptions: { recordings: [path.join(FIXTURES, "long20k.jsonl")], seed: 200 } });

  /** A finger drag on the list: touchstart, small scroll steps, touchend. */
  async function drag(page: Page, dy: number) {
    await page.evaluate(async (dy) => {
      const list = document.querySelector<HTMLElement>("main.list")!;
      list.dispatchEvent(new Event("touchstart"));
      const steps = Math.ceil(Math.abs(dy) / 12);
      for (let i = 0; i < steps; i++) {
        list.dispatchEvent(new Event("touchmove"));
        list.scrollTop += Math.sign(dy) * 12;
        await new Promise((r) => setTimeout(r, 16));
      }
      list.dispatchEvent(new Event("touchend"));
    }, dy);
  }

  // S11: the user scrolls up while a long reply streams in at the bottom.
  // The rows they scrolled to stay where they are (the list neither follows
  // the reply nor creeps toward newer text as it grows), and "jump to
  // latest" shows.
  test("scrolling up while a reply streams holds the view", async ({ page }) => {
    await paceLive(page);
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport({ timeout: 30_000 });
    await page.waitForTimeout(500);
    await composer(page).fill("Write about otters");
    await sendButton(page).tap();
    const reply = page.locator(".bubble-agent", { hasText: "Otters" });
    await expect(reply).toHaveClass(/is-streaming/);
    await page.waitForTimeout(800);
    await drag(page, -360);
    await page.waitForTimeout(400);
    const top = () => reply.evaluate((el) => el.getBoundingClientRect().top);
    const before = await top();
    await page.waitForTimeout(1000);
    await expect(reply).toHaveClass(/is-streaming/);
    expect(Math.abs((await top()) - before)).toBeLessThanOrEqual(1);
    await expect(page.locator(".jump.is-visible")).toHaveCount(1);
  });

  // S10: at the bottom, the list follows a streaming reply, also after a
  // tap on the list (a touch without a scroll must not unpin it).
  test("a reply streaming at the bottom is followed, also after a tap", async ({ page }) => {
    await paceLive(page);
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport({ timeout: 30_000 });
    await page.waitForTimeout(500);
    await composer(page).fill("Write about otters");
    await sendButton(page).tap();
    const reply = page.locator(".bubble-agent", { hasText: "Otters" });
    await expect(reply).toHaveClass(/is-streaming/);
    await drag(page, 0);
    await page.waitForTimeout(500);
    await expect(reply).toHaveClass(/is-streaming/);
    await expect(page.locator("main.list")).toHaveAttribute("data-pinned", "1");
    await expect(page.locator(".jump.is-visible")).toHaveCount(0);
    await expect(reply).toHaveClass(/is-complete/, { timeout: 45_000 });
    await page.waitForTimeout(800);
    const off = await page.evaluate(() => {
      const el = document.querySelector<HTMLElement>("main.list")!;
      return Math.round(el.scrollHeight - el.clientHeight - el.scrollTop);
    });
    expect(off).toBeLessThanOrEqual(1);
  });

  // S5: sending from a scrolled-up position brings the list to the bottom,
  // and "jump to latest" (with its unread dot) goes away.
  test("sending while scrolled up hides jump to latest", async ({ page }) => {
    await page.goto("/?qa=1");
    await waitOnline(page);
    await expect(page.locator('[data-id="seed:199"]')).toBeInViewport({ timeout: 30_000 });
    await page.waitForTimeout(500);
    await drag(page, -1200);
    await expect(page.locator(".jump.is-visible")).toHaveCount(1);
    await composer(page).fill("hello");
    await sendButton(page).tap();
    await expect(page.locator(".bubble-user", { hasText: /^hello$/ })).toHaveCount(1);
    // Eases to the bottom (slowly when the machine is loaded and frames are long).
    await expect
      .poll(() =>
        page.evaluate(() => {
          const el = document.querySelector<HTMLElement>("main.list")!;
          return Math.round(el.scrollHeight - el.clientHeight - el.scrollTop);
        }),
      )
      .toBeLessThanOrEqual(1);
    await expect(page.locator(".jump.is-visible")).toHaveCount(0);
    await expect(page.locator(".jump.has-unread")).toHaveCount(0);
  });
});
