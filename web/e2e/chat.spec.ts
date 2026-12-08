import { bubbles, composer, expect, sendButton, test, waitOnline } from "./fixtures";

test.describe("chat", () => {
  test("send ping shows reply pong", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await composer(page).fill("ping");
    await sendButton(page).click();
    await expect(page.locator(".bubble-user", { hasText: "ping" })).toBeVisible();
    const pong = page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ });
    await expect(pong).toBeVisible({ timeout: 15_000 });
    // Exactly one copy of each (the optimistic bubble is replaced, not duplicated).
    await expect(page.locator(".bubble-user", { hasText: /^ping$/ })).toHaveCount(1);
    await expect(pong).toHaveCount(1);
    await expect(page.locator(".bubble-user", { hasText: /^ping$/ })).not.toHaveClass(/is-sending/);
  });

  test("works without IndexedDB (private modes): connects, sends and gets the reply", async ({ page }) => {
    await page.addInitScript(() => {
      Object.defineProperty(window, "indexedDB", {
        configurable: true,
        get() {
          throw new DOMException("IndexedDB is unavailable", "InvalidStateError");
        },
      });
    });
    await page.goto("/");
    await waitOnline(page);
    await composer(page).fill("ping");
    await sendButton(page).click();
    await expect(page.locator(".bubble-user", { hasText: /^ping$/ })).toBeVisible();
    await expect(page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ })).toBeVisible({ timeout: 15_000 });
    await expect(page.locator(".bubble-user", { hasText: /^ping$/ })).not.toHaveClass(/is-sending/);
  });

  test("own message appears within one frame of tap", async ({ page }) => {
    // Hold every client → server frame for 3 s: the bubble must not wait on it.
    await page.routeWebSocket(/\/ws$/, (ws) => {
      const server = ws.connectToServer();
      ws.onMessage((m) => setTimeout(() => server.send(m), 3000));
      server.onMessage((m) => ws.send(m));
    });
    await page.goto("/");
    await waitOnline(page);
    await composer(page).fill("instant");
    await page.evaluate(() => {
      const w = window as unknown as { __tap: { inFrame?: boolean; sending?: boolean } };
      w.__tap = {};
      const btn = document.querySelector("[data-composer] button[type=submit]")!;
      btn.addEventListener(
        "click",
        () => {
          // The next animation frame is the first paint after the tap.
          requestAnimationFrame(() => {
            const b = [...document.querySelectorAll("main.list .bubble-user")].find(
              (el) => el.textContent === "instant",
            );
            w.__tap.inFrame = !!b && b.getBoundingClientRect().height > 0;
            w.__tap.sending = !!b?.classList.contains("is-sending");
          });
        },
        { capture: true, once: true },
      );
    });
    await sendButton(page).click();
    await page.waitForFunction(() => (window as unknown as { __tap: { inFrame?: boolean } }).__tap.inFrame !== undefined);
    const tap = await page.evaluate(() => (window as unknown as { __tap: object }).__tap);
    expect(tap).toEqual({ inFrame: true, sending: true });
    await expect(page.locator(".bubble-user", { hasText: "instant" })).toBeInViewport();
  });

  test("Enter sends, Shift+Enter newline", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const ta = composer(page);
    await ta.click();
    await page.keyboard.type("line one");
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type("line two");
    await expect(ta).toHaveValue("line one\nline two");
    await expect(bubbles(page)).toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(ta).toHaveValue("");
    await expect(ta).toBeFocused();
    const sent = page.locator(".bubble-user").last();
    await expect(sent).toHaveText("line one\nline two");
  });
});
