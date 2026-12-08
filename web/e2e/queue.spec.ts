// Up next end to end: messages sent while the bot is busy wait in the tray
// above the composer, not in the chat. The fake gateway replays queue.jsonl
// (a 20-second turn, two queued sends, the second deleted) or
// queue-steer.jsonl (a 20-second turn, one queued send, steered into it).
// The fake sends everything at once, so the turn after the last recorded
// request (the delete or the steer) finishes immediately.

import { existsSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { composer, expect, sendButton, test, waitOnline } from "./fixtures";
import { RECORDINGS } from "./server";

const SLOW = "Use the terminal tool to run exactly `sleep 20`, then reply with exactly: done";

const tray = (page: Page) => page.locator(".upnext");
const rows = (page: Page) => page.locator(".upnext-row");
const userBubble = (page: Page, text: string) => page.locator("main.list .bubble-user", { hasText: text });
const placeholders = (page: Page) => page.locator("main.list .bubble-agent.thinking, main.list .bubble-agent.typing");
/** The texts of the chat's bubbles, top to bottom. */
const bubbleTexts = (page: Page) => page.locator("main.list .bubble").allInnerTexts();
const agentBubble = (page: Page, text: string) =>
  page.locator("main.list .bubble-agent", { hasText: new RegExp(`^\\s*${text}\\s*$`) });

function needs(recording: string): void {
  test.skip(
    !existsSync(path.join(RECORDINGS, recording)),
    `${recording} is not recorded (see internal/hermes/testdata/recordings/README.md)`,
  );
}

async function send(page: Page, text: string): Promise<void> {
  await composer(page).fill(text);
  await sendButton(page).click();
}

/** Sends the slow prompt and waits until the bot is busy with it. */
async function startSlowTurn(page: Page): Promise<void> {
  await page.goto("/");
  await waitOnline(page);
  await send(page, SLOW);
  await expect(userBubble(page, "sleep 20")).toBeVisible();
  // The turn has started its tool call: the agent is busy, so sends wait.
  await expect(page.locator(".header-face .face")).toHaveClass(/is-thinking/, { timeout: 20_000 });
}

test.describe("up next", () => {
  test.describe("delete", () => {
    test.use({ serverOptions: { recordings: ["queue.jsonl"] } });
    test.beforeEach(() => needs("queue.jsonl"));

    test("busy sends wait in the tray; trash deletes one, the other runs after the reply", async ({ page }) => {
      await startSlowTurn(page);

      await send(page, "Reply with exactly: one");
      await expect(tray(page)).toBeVisible();
      await expect(tray(page)).toContainText("Up next, after this reply");
      await expect(rows(page)).toHaveCount(1);
      await expect(rows(page).first().locator(".upnext-text")).toHaveText("Reply with exactly: one");
      // Not a chat bubble while it waits, and no second thinking row for it.
      await expect(userBubble(page, "Reply with exactly: one")).toHaveCount(0);
      await expect(placeholders(page)).toHaveCount(1);
      // The tray took its room from the list, which stayed at the bottom.
      await expect
        .poll(() =>
          page.evaluate(() => {
            const l = document.querySelector<HTMLElement>("main.list")!;
            return l.scrollHeight - l.scrollTop - l.clientHeight;
          }),
        )
        .toBeLessThanOrEqual(2);
      await expect(page.locator("main.list .bubble").last()).toBeInViewport();
      // Listed by the server: it can be deleted now.
      await expect(rows(page).first().getByRole("button", { name: "Delete" })).toBeEnabled();

      await send(page, "Reply with exactly: two");
      await expect(tray(page)).toContainText("+1 more");
      await expect(userBubble(page, "Reply with exactly: two")).toHaveCount(0);
      await expect(placeholders(page)).toHaveCount(1);

      // Tap the tray to see both, then delete the second.
      await page.locator(".upnext-toggle").click();
      await expect(rows(page)).toHaveCount(2);
      const second = rows(page).nth(1);
      await expect(second.locator(".upnext-text")).toHaveText("Reply with exactly: two");
      await expect(second.getByRole("button", { name: "Delete" })).toBeEnabled();
      await second.getByRole("button", { name: "Delete" }).click();

      // The slow turn ends, then Hermes runs "one": it leaves the tray for the chat.
      await expect(agentBubble(page, "done")).toBeVisible({ timeout: 20_000 });
      await expect(userBubble(page, "Reply with exactly: one")).toBeVisible({ timeout: 20_000 });
      await expect(agentBubble(page, "one")).toBeVisible({ timeout: 20_000 });
      await expect(tray(page)).toHaveCount(0);
      // The deleted one never runs.
      await expect(userBubble(page, "Reply with exactly: two")).toHaveCount(0);
      // "one" sits after the reply it waited for, before its own.
      const texts = (await bubbleTexts(page)).map((t) => t.trim());
      const at = (t: string) => texts.lastIndexOf(t);
      expect(at("done")).toBeLessThan(at("Reply with exactly: one"));
      expect(at("Reply with exactly: one")).toBeLessThan(at("one"));
      // Also after a reload (the journal has the same order).
      await page.reload();
      await waitOnline(page);
      await expect(agentBubble(page, "one")).toBeVisible();
      expect((await bubbleTexts(page)).map((t) => t.trim())).toEqual(texts);
    });
  });

  test.describe("steer", () => {
    test.use({ serverOptions: { recordings: ["queue-steer.jsonl"] } });
    test.beforeEach(() => needs("queue-steer.jsonl"));

    test("Steer hands a waiting message to the running reply", async ({ page }) => {
      await startSlowTurn(page);

      const text = "When you reply, add a final line with exactly: steered";
      await send(page, text);
      const row = rows(page).first();
      await expect(row.locator(".upnext-text")).toHaveText(text);
      const steer = row.getByRole("button", { name: "Steer" });
      await expect(steer).toBeEnabled();

      // The handover may be brief: note whether "Steering…" ever showed.
      await page.evaluate(() => {
        const w = window as unknown as { sawSteering?: boolean };
        w.sawSteering = false;
        const check = () => {
          if (document.querySelector(".upnext-steering")?.textContent === "Steering…") w.sawSteering = true;
        };
        new MutationObserver(check).observe(document.body, { subtree: true, childList: true, characterData: true });
      });
      await steer.click();

      await expect(userBubble(page, text)).toBeVisible({ timeout: 20_000 });
      await expect(page.locator("main.list .bubble-agent", { hasText: "steered" })).toBeVisible({ timeout: 20_000 });
      await expect(tray(page)).toHaveCount(0);
      expect(await page.evaluate(() => (window as unknown as { sawSteering?: boolean }).sawSteering)).toBe(true);
      // The steered message sits after the reply it steered, live and after a reload.
      const order = async () => {
        const texts = (await bubbleTexts(page)).map((t) => t.trim());
        return { reply: texts.findIndex((t) => /steered$/.test(t) && t.startsWith("done")), steer: texts.lastIndexOf(text) };
      };
      let o = await order();
      expect(o.reply).toBeGreaterThanOrEqual(0);
      expect(o.steer).toBeGreaterThan(o.reply);
      await page.reload();
      await waitOnline(page);
      await expect(userBubble(page, text)).toBeVisible();
      o = await order();
      expect(o.reply).toBeGreaterThanOrEqual(0);
      expect(o.steer).toBeGreaterThan(o.reply);
    });
  });
});
