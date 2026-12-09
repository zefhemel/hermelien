// Chats end to end (spec "Testing", E2E): the Go server and its fake gateway
// replaying synthetic scripts (synthetic.ts) where the agent has a second
// chat, "Trip notes" (its own session and replay epoch), beside the Bot Chat.

import path from "node:path";
import type { Page } from "@playwright/test";
import { bubbles, composer, expect, sendButton, test, waitOnline } from "./fixtures";
import { CHATS_ANSWERS, chatsFixture } from "./global-setup";
import { FIXTURES } from "./server";
import { BOT_AFTER, BOT_ROWS, GARDEN, NEW_CHAT, TRIP, TRIP_LATER, TRIP_ROWS, TRIP_TURN, WAKE_REPLY, type ChatsFlow } from "./synthetic";

const recordings = (flow: ChatsFlow) => ({
  serverOptions: { recordings: [path.join(FIXTURES, chatsFixture(flow)), path.join(FIXTURES, CHATS_ANSWERS)] },
});

const menu = (page: Page) => page.getByRole("navigation", { name: "Menu" });
const chatRow = (page: Page, title: string) => menu(page).locator("button.nav-row", { hasText: title });
/** The chat's title line under the agent's name ("Main chat" for the Bot Chat). */
const chatTitle = (page: Page) => page.locator("header .chat-title");
/** Home: the menu's Main chat row. */
async function goMain(page: Page): Promise<void> {
  await showMenu(page);
  await menu(page).locator(".nav-main").first().click();
  await expect(chatTitle(page)).toHaveText("Main chat");
}
const approvalCard = (page: Page) => page.locator(".prompt-card.prompt-approval");
/** The Bot Chat's history as the list shows it (its reply's chip shows the chat's title). */
const botChatShown = async (page: Page) => {
  await expect(page.locator(".bubble-user", { hasText: BOT_ROWS.user })).toBeVisible();
  await expect(page.locator(".bubble-agent", { hasText: "Your notes are in" })).toBeVisible();
  // The chip's title is looked up after the list paints: wait for it, so the texts compare.
  await expect(page.locator("main.list .ref-chip.ref-session")).toHaveText(TRIP.title);
};
/** The Bot Chat message scripted after Trip notes' turn: once a device shows it, it has had all of the turn's events. */
const afterTurn = (page: Page) => page.locator(".bubble-agent", { hasText: BOT_AFTER });
const tripText = [TRIP_ROWS.user, TRIP_ROWS.reply, TRIP_TURN.first, TRIP_TURN.last, "Pack my bag", TRIP_LATER.user];

/** Trip notes' newest history page, as the switch to it fetches it. */
const tripHistory = (page: Page) =>
  page.waitForResponse((r) => {
    const u = new URL(r.url());
    return u.pathname === "/api/history" && u.searchParams.get("sessionId") === TRIP.id && !u.searchParams.get("before");
  });
/**
 * Trip notes' turn shows each of its messages once (its live copies; the
 * transcript's are left out). The exchange only the after-turn transcript
 * has shows too, so this fails, rather than passing with no copies to
 * leave out, if the page served is an earlier read.
 */
async function expectTurnOnce(page: Page): Promise<void> {
  await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.last })).toBeVisible();
  await expect(page.locator(".bubble-user", { hasText: TRIP_LATER.user })).toBeVisible();
  await expect(page.locator(".bubble-agent", { hasText: TRIP_LATER.reply })).toBeVisible();
  // The page's rows are merged after the response: let the list render them.
  await page.waitForTimeout(300);
  await expect(page.locator(".bubble-user", { hasText: "Pack my bag for Lisbon" })).toHaveCount(1);
  await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.first })).toHaveCount(1);
  await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.last })).toHaveCount(1);
}

/** Shows the menu: a sidebar by default on a wide screen (≥ 900 px), else behind the header's burger. */
async function showMenu(page: Page): Promise<void> {
  if (page.viewportSize()!.width < 900) await page.locator("header").getByRole("button", { name: "Menu" }).click();
  await expect(menu(page)).toBeVisible();
}

/** Opens Trip notes from the menu and waits for its history. */
async function openTrip(page: Page): Promise<void> {
  await showMenu(page);
  await chatRow(page, TRIP.title).click();
  await expect(chatTitle(page)).toHaveText(TRIP.title);
  await expect(page.locator(".bubble-agent", { hasText: TRIP_ROWS.reply })).toBeVisible();
  await expect(page.locator(".bubble-user", { hasText: BOT_ROWS.user })).toHaveCount(0);
}

test.describe("a turn in another chat", () => {
  test.use(recordings("turn"));

  test("switch, send, streamed reply, approve there, then back to an unchanged Bot Chat", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await botChatShown(page);
    const before = await bubbles(page).allTextContents();
    const listRequests: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "GET" && new URL(r.url()).pathname === "/api/agents/default/sessions") listRequests.push(r.url());
    });

    await openTrip(page);
    await expect(composer(page)).toHaveAttribute("placeholder", `Reply in ${TRIP.title}`);
    const listed = listRequests.length;
    await composer(page).fill("Pack my bag for Lisbon");
    await sendButton(page).click();
    await expect(page.locator(".bubble-user", { hasText: "Pack my bag for Lisbon" })).toBeVisible();

    // Streamed up to the approval, which waits in this chat.
    await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.first })).toBeVisible({ timeout: 15_000 });
    const card = approvalCard(page);
    await expect(card).toBeVisible();
    await expect(card.locator(".prompt-detail")).toContainText(TRIP_TURN.command);
    // The turn's sessions.changed reloads the menu's list, where the menu stays
    // shown (a sidebar: the overlay on a narrow screen closed on the pick).
    if (page.viewportSize()!.width >= 900) await expect.poll(() => listRequests.length).toBeGreaterThan(listed);
    await card.getByRole("button", { name: "Allow once" }).click();
    await expect(page.locator(".prompt-card.is-closed")).toContainText("You allowed this once");
    await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.last })).toBeVisible({ timeout: 15_000 });

    await goMain(page);
    await botChatShown(page);
    await expect(afterTurn(page)).toBeVisible({ timeout: 15_000 });
    await expect(approvalCard(page)).toHaveCount(0);
    expect(await bubbles(page).allTextContents()).toEqual([...before, `${BOT_AFTER}\n`]);

    // Back in Trip notes, whose newest transcript page now holds the turn: each message once.
    const page1 = tripHistory(page);
    await openTrip(page);
    await page1;
    await expectTurnOnce(page);
  });

  test("a second device stays on the Bot Chat and never shows the other chat", async ({ page, browser, server }) => {
    const other = await browser.newContext({ baseURL: server.url });
    try {
      const second = await other.newPage();
      await second.goto("/");
      await waitOnline(second);
      await botChatShown(second);
      const before = await bubbles(second).allTextContents();

      await page.goto("/");
      await waitOnline(page);
      await openTrip(page);
      await composer(page).fill("Pack my bag for Lisbon");
      await sendButton(page).click();
      await approvalCard(page).getByRole("button", { name: "Allow once" }).click();
      await expect(page.locator(".bubble-agent", { hasText: TRIP_TURN.last })).toBeVisible({ timeout: 15_000 });

      // The other chat ran its whole turn meanwhile. Once the Bot Chat message
      // that follows it shows, the second device has had all of the turn's
      // events, and it still shows its Bot Chat only.
      await expect(afterTurn(second)).toBeVisible({ timeout: 15_000 });
      await expect(chatTitle(second)).toHaveText("Main chat");
      await botChatShown(second);
      expect(await bubbles(second).allTextContents()).toEqual([...before, `${BOT_AFTER}\n`]);
      for (const text of tripText) await expect(second.locator("main.list", { hasText: text })).toHaveCount(0);
      await expect(second.locator(".prompt-card")).toHaveCount(0);

      // It had the other chat's turn all along, and the transcript has it too: there once, once it switches.
      const page1 = tripHistory(second);
      await openTrip(second);
      await page1;
      await expectTurnOnce(second);
    } finally {
      await other.close();
    }
  });

  test("an @session chip opens its chat", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const chip = page.locator("main.list button.ref-chip.ref-session");
    await expect(chip).toHaveText(TRIP.title);
    await chip.click();
    await expect(chatTitle(page)).toHaveText(TRIP.title);
    await expect(page.locator(".bubble-agent", { hasText: TRIP_ROWS.reply })).toBeVisible();
    await expect(page.locator(".bubble-user", { hasText: BOT_ROWS.user })).toHaveCount(0);
  });
});

test.describe("background work in another chat", () => {
  test.use(recordings("wake"));

  test("a \"Background task finished\" notice opens its task card", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await openTrip(page);
    await expect(page.locator(".bubble-agent", { hasText: WAKE_REPLY })).toBeVisible({ timeout: 15_000 });
    const notice = page.locator("main.list .notice-row", { hasText: "Background task finished" });
    await expect(notice).toHaveCount(1);
    await notice.getByRole("button", { name: "Background task finished" }).click();
    const sheet = page.getByRole("dialog");
    await expect(sheet.locator("h2")).toHaveText(/command in the background/);
    await expect(sheet).toContainText("Finished");
  });
});

test.describe("archive", () => {
  test.use(recordings("archive"));

  test("archives a chat from the menu, and Undo brings it back", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await showMenu(page);
    const row = chatRow(page, GARDEN.title);
    await expect(row).toBeVisible();

    const archived = page.waitForResponse((r) => r.url().endsWith(`/sessions/${GARDEN.id}/archive`) && r.request().method() === "POST");
    await menu(page).getByRole("button", { name: `More for ${GARDEN.title}` }).click();
    await menu(page).getByRole("button", { name: "Archive" }).click();
    await expect(row).toHaveCount(0);
    const toast = menu(page).locator(".nav-toast");
    await expect(toast).toContainText("Archived");
    // Hermes refused the first try (a stale revision); the retry went through.
    expect((await archived).ok()).toBe(true);
    await expect(row).toHaveCount(0);
    await expect(menu(page).locator(".nav-note.is-error")).toHaveCount(0);

    const restored = page.waitForResponse((r) => r.url().endsWith(`/sessions/${GARDEN.id}/archive`) && r.request().method() === "POST");
    await toast.getByRole("button", { name: "Undo" }).click();
    await expect(row).toBeVisible();
    await expect(toast).toHaveCount(0);
    expect((await restored).ok()).toBe(true);
    await expect(menu(page).locator(".nav-note.is-error")).toHaveCount(0);
    await expect(row).toBeVisible();
    await expect(chatRow(page, TRIP.title)).toBeVisible();
  });
});

test.describe("new chat", () => {
  test.use(recordings("new"));

  test("+ on the agent's header, type, send: the reply streams into the new chat, which then shows in the menu", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await botChatShown(page);
    await showMenu(page);
    await expect(chatRow(page, TRIP.title)).toBeVisible();
    await expect(chatRow(page, NEW_CHAT.title)).toHaveCount(0);

    await menu(page).getByRole("button", { name: /^New chat with / }).click();
    if (page.viewportSize()!.width < 900) await expect(menu(page)).toBeHidden();
    await expect(chatTitle(page)).toHaveText("New chat");
    await expect(bubbles(page)).toHaveCount(0);
    await expect(composer(page)).toHaveAttribute("placeholder", /^Message /);
    await expect(composer(page)).toBeFocused();

    const created = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/agents/default/sessions" && r.request().method() === "POST");
    await composer(page).fill(NEW_CHAT.first);
    await sendButton(page).click();
    expect((await created).status()).toBe(201);
    await expect(page.locator(".bubble-user", { hasText: NEW_CHAT.first })).toBeVisible();
    await expect(page.locator(".bubble-agent", { hasText: NEW_CHAT.reply })).toBeVisible({ timeout: 15_000 });
    await expect(page.locator(".bubble-user", { hasText: BOT_ROWS.user })).toHaveCount(0);
    await expect(composer(page)).toHaveAttribute("placeholder", `Reply in ${NEW_CHAT.title}`);
    await expect(chatTitle(page)).toHaveText(NEW_CHAT.title);

    await showMenu(page);
    await expect(chatRow(page, NEW_CHAT.title)).toBeVisible();
    await expect(chatRow(page, NEW_CHAT.title)).toHaveClass(/is-open/);
    await expect(chatRow(page, TRIP.title)).toBeVisible();

    // The Bot Chat is as it was.
    await menu(page).locator(".nav-main").first().click();
    await botChatShown(page);
    await expect(page.locator(".bubble-agent", { hasText: NEW_CHAT.reply })).toHaveCount(0);
  });
});

test.describe("menu on load", () => {
  test.use(recordings("turn"));

  test("at 1280 px the menu shows beside the chat", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto("/");
    await waitOnline(page);
    await expect(menu(page)).toBeVisible();
    await expect(menu(page)).toHaveClass(/is-sidebar/);
    await expect(chatRow(page, TRIP.title)).toBeVisible();
    await botChatShown(page);
  });

  test("the title line arriving moves nothing in the list", async ({ page }) => {
    // Hold the chats chunk back (it brings the title line) until the list is painted.
    let release = () => {};
    const held = new Promise<void>((r) => (release = r));
    await page.route(/\/assets\/chats-[^/]*\.js$/, async (route) => {
      await held;
      await route.continue();
    });
    await page.goto("/");
    await waitOnline(page);
    const row = page.locator("main.list .list-content > [data-id]").last();
    await expect(row).toBeVisible();
    await expect(chatTitle(page)).toHaveCount(0);
    await page.waitForTimeout(300);
    const before = (await row.boundingBox())!.y;
    // Every frame from here: where the row is.
    await page.evaluate(() => {
      const w = window as unknown as { ys: number[] };
      w.ys = [];
      const tick = () => {
        const r = document.querySelectorAll("main.list .list-content > [data-id]");
        w.ys.push(Math.round(r[r.length - 1].getBoundingClientRect().y));
        if (w.ys.length < 60) requestAnimationFrame(tick);
      };
      tick();
    });
    release();
    await expect(chatTitle(page)).toHaveText("Main chat");
    await page.waitForFunction(() => (window as unknown as { ys: number[] }).ys.length >= 60);
    const ys = await page.evaluate(() => (window as unknown as { ys: number[] }).ys);
    expect(new Set(ys)).toEqual(new Set([Math.round(before)]));
  });

  test("the title line's buttons are big enough to tap (≥ 24 px tall, ⋯ ≥ 32 px wide)", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await expect(chatTitle(page)).toHaveText("Main chat");
    const title = (await page.locator("header .chat-title").boundingBox())!;
    const more = (await page.locator("header .chat-more").boundingBox())!;
    expect(title.height).toBeGreaterThanOrEqual(24);
    expect(more.height).toBeGreaterThanOrEqual(24);
    expect(more.width).toBeGreaterThanOrEqual(32);
    // The two don't overlap: a tap on ⋯ never opens the menu.
    expect(title.x + title.width).toBeLessThanOrEqual(more.x + 0.5);
  });

  test("at 375 px the menu is hidden until the burger is tapped", async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 812 });
    await page.goto("/");
    await waitOnline(page);
    await botChatShown(page);
    await expect(menu(page)).toBeHidden();
    await page.locator("header").getByRole("button", { name: "Menu" }).click();
    await expect(menu(page)).toBeVisible();
    await expect(menu(page)).toHaveClass(/is-overlay/);
    await chatRow(page, TRIP.title).click();
    await expect(menu(page)).toBeHidden();
    await expect(chatTitle(page)).toHaveText(TRIP.title);
  });
});
