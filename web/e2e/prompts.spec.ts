// Approvals and questions end to end: a Hermelien server whose fake gateway
// replays approval.jsonl or clarify.jsonl (one recording per server: the fake
// gateway does not chain two prompt turns on one connection).

import { existsSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { composer, expect, network, sendButton, test, waitOnline } from "./fixtures";
import { RECORDINGS } from "./server";

const approvalCard = (page: Page) => page.locator(".prompt-card.prompt-approval");
const openCards = (page: Page) => page.locator(".prompt-card:not(.is-closed)");
const closedCards = (page: Page) => page.locator(".prompt-card.is-closed");

async function submit(page: Page, text: string): Promise<void> {
  await page.goto("/");
  await waitOnline(page);
  await composer(page).fill(text);
  await sendButton(page).click();
}

function needs(recording: string): void {
  test.skip(
    !existsSync(path.join(RECORDINGS, recording)),
    `${recording} is not recorded (see internal/hermes/testdata/recordings/README.md)`,
  );
}

test.describe("approvals", () => {
  test.use({ serverOptions: { recordings: ["approval.jsonl"] } });
  test.beforeEach(() => needs("approval.jsonl"));

  test("allow once collapses the card and the reply follows", async ({ page }) => {
    await submit(page, "Run the probe command");
    const card = approvalCard(page);
    await expect(card).toBeVisible({ timeout: 20_000 });
    await expect(card.locator(".prompt-detail")).toContainText("rm -rf /tmp/hermelien-approval-probe");
    // Only the offered choices, never "session".
    await expect(card.getByRole("button")).toHaveText(["Allow once", "Don't allow", "Always allow"]);

    await card.getByRole("button", { name: "Allow once" }).click();
    await expect(closedCards(page)).toHaveCount(1);
    await expect(closedCards(page)).toContainText("You allowed this once");
    await expect(openCards(page)).toHaveCount(0);
    await expect(page.locator(".bubble-agent", { hasText: /^\s*Done\.\s*$/ })).toBeVisible({ timeout: 20_000 });
  });

  test("reload mid-prompt keeps the card", async ({ page }) => {
    await submit(page, "Run the probe command");
    await expect(approvalCard(page)).toBeVisible({ timeout: 20_000 });

    await page.reload();
    await waitOnline(page);
    // Rebuilt from the snapshot/journal: one card, still answerable.
    await expect(approvalCard(page)).toHaveCount(1);
    const once = approvalCard(page).getByRole("button", { name: "Allow once" });
    await expect(once).toBeEnabled();
    await once.click();
    await expect(closedCards(page)).toContainText("You allowed this once");
    await expect(page.locator(".bubble-agent", { hasText: /^\s*Done\.\s*$/ })).toBeVisible({ timeout: 20_000 });
  });

  test("offline disables the buttons", async ({ page, context }) => {
    const net = await network(context);
    await submit(page, "Run the probe command");
    const card = approvalCard(page);
    await expect(card).toBeVisible({ timeout: 20_000 });

    await net.setOffline(true);
    await expect(page.locator(".status")).toHaveText(/Offline/);
    await expect(card.locator(".prompt-offline")).toHaveText("You're offline");
    for (const b of await card.getByRole("button").all()) await expect(b).toBeDisabled();

    await net.setOffline(false);
    await waitOnline(page);
    const once = card.getByRole("button", { name: "Allow once" });
    await expect(once).toBeEnabled({ timeout: 20_000 });
    await expect(card.locator(".prompt-offline")).toHaveCount(0);
    await once.click();
    await expect(closedCards(page)).toContainText("You allowed this once");
  });
});

test.describe("questions", () => {
  test.use({ serverOptions: { recordings: ["clarify.jsonl"] } });
  test.beforeEach(() => needs("clarify.jsonl"));

  test("two question cards are answered in order", async ({ page }) => {
    await submit(page, "Ask me two questions");

    const colour = page.locator(".prompt-question", { hasText: "Pick a colour" });
    await expect(colour).toBeVisible({ timeout: 20_000 });
    await expect(colour.locator(".prompt-badge")).toHaveCount(1);
    await colour.getByRole("button", { name: /^red$/ }).click();
    await expect(page.locator(".prompt-card.is-closed", { hasText: "Pick a colour" })).toContainText("red");

    const fruits = page.locator(".prompt-question", { hasText: "Pick fruits" });
    await expect(fruits).toBeVisible({ timeout: 20_000 });
    await fruits.getByRole("checkbox", { name: /apple/ }).check();
    await fruits.getByRole("checkbox", { name: /plum/ }).check();
    await fruits.getByRole("button", { name: "Send" }).click();

    await expect(closedCards(page)).toHaveCount(2);
    await expect(page.locator(".prompt-card.is-closed", { hasText: "Pick fruits" })).toContainText("apple, plum");
    await expect(openCards(page)).toHaveCount(0);
    await expect(page.locator(".bubble-agent", { hasText: "You picked" })).toBeVisible({ timeout: 20_000 });
    // The first card stays above the second.
    const tops = await closedCards(page).evaluateAll((els) => els.map((e) => e.getBoundingClientRect().top));
    expect(tops[0]).toBeLessThan(tops[1]);
    await expect(closedCards(page).first()).toContainText("Pick a colour");
  });
});
