// Push notifications end to end (Chromium): Notification and PushManager are
// stubbed by an init script (pushstub.ts) whose subscription points at a fake
// push service in this process (fakepush.ts), which the server is allowed to
// POST to (--push-allow-endpoint) and which decrypts what it gets. Real
// delivery through a browser vendor's push service and the system
// notification UI are not covered here.

import { existsSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { startFakePush, type FakePush } from "./fakepush";
import { composer, expect, sendButton, test as base, waitOnline } from "./fixtures";
import { stubPush } from "./pushstub";
import { RECORDINGS } from "./server";

const test = base.extend<{ recording: string; fakePush: FakePush; pushStub: void }>({
  recording: ["chat.jsonl", { option: true }],
  fakePush: async ({}, use) => {
    const f = await startFakePush();
    await use(f);
    await f.close();
  },
  serverOptions: async ({ recording, fakePush }, use) => {
    await use({ recordings: [recording], pushAllow: `${fakePush.url}/sub/` });
  },
  pushStub: [
    async ({ page, fakePush }, use) => {
      await stubPush(page, fakePush.subscription());
      await use();
    },
    { auto: true },
  ],
});

test.skip(({ browserName }) => browserName !== "chromium", "PushManager is stubbed for Chromium only");

const banner = (page: Page) => page.locator(".push-offer");
const approvalCard = (page: Page) => page.locator(".prompt-card.prompt-approval");
const pushSwitch = (page: Page) => page.getByRole("switch", { name: "Notifications" });
const requests = (page: Page) => page.evaluate(() => (window as unknown as { __pushStub: { requests: number } }).__pushStub.requests);
const agentName = async (page: Page) => (await page.locator("h1.title").innerText()).trim();

function needs(recording: string): void {
  test.skip(
    !existsSync(path.join(RECORDINGS, recording)),
    `${recording} is not recorded (see internal/hermes/testdata/recordings/README.md)`,
  );
}

/** Opens the bot sheet (which needs the cards chunk) and waits for its Notifications switch. */
async function openBotSheet(page: Page): Promise<void> {
  await page.locator(".header-face").click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(pushSwitch(page)).toBeVisible();
}

async function closeBotSheet(page: Page): Promise<void> {
  await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
}

const subscriptionPut = (page: Page) =>
  page.waitForResponse((r) => r.url().endsWith("/api/push/subscription") && r.request().method() === "PUT");

test.describe("push with chat.jsonl", () => {
  test.beforeEach(() => needs("chat.jsonl"));

  test("no banner and no permission request at launch", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    // The cards chunk (banner, bot sheet) is in, and the server sends pushes.
    await openBotSheet(page);
    await closeBotSheet(page);
    await page.waitForTimeout(3000);
    await expect(banner(page)).toHaveCount(0);
    expect(await requests(page)).toBe(0);
  });

  test("a reply while hidden reaches the push service", async ({ page, fakePush }) => {
    await page.goto("/");
    await waitOnline(page);
    const name = await agentName(page);
    await openBotSheet(page);
    await expect(pushSwitch(page)).toHaveAttribute("aria-checked", "false");
    const put = subscriptionPut(page);
    await pushSwitch(page).click();
    expect((await put).status()).toBe(204);
    await expect(pushSwitch(page)).toHaveAttribute("aria-checked", "true");
    await closeBotSheet(page);

    // The page goes to the background: the client tells the server.
    await page.evaluate(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await composer(page).fill("ping");
    await sendButton(page).click();
    await expect(page.locator(".bubble-agent", { hasText: /^\s*pong\s*$/ })).toBeVisible({ timeout: 20_000 });

    await expect.poll(() => fakePush.received().length, { timeout: 20_000 }).toBeGreaterThan(0);
    await page.waitForTimeout(1000); // nothing else follows
    const got = fakePush.received();
    expect(got).toHaveLength(1);
    const [{ headers, payload }] = got;
    expect(headers["content-encoding"]).toBe("aes128gcm");
    expect(headers["authorization"]).toMatch(/^vapid t=/);
    expect(headers["ttl"]).toBeTruthy();
    expect(payload.web_push).toBe(8030);
    expect(payload.notification.title).toBe(name);
    expect(payload.notification.navigate).toMatch(/\/\?agent=default$/);
  });

  test("a deep link to a gone card just opens the chat", async ({ page }) => {
    const errors: Error[] = [];
    page.on("pageerror", (e) => errors.push(e));
    await page.goto("/?agent=default&open=p%3Anope");
    await waitOnline(page);
    await expect(composer(page)).toBeVisible();
    await expect.poll(() => new URL(page.url()).search).toBe("");
    await page.waitForTimeout(1000);
    await expect(page.getByRole("alert")).toHaveCount(0);
    expect(errors).toEqual([]);
  });
});

test.describe("push with approval.jsonl", () => {
  test.use({ recording: "approval.jsonl" });
  test.beforeEach(() => needs("approval.jsonl"));

  test("an approval offers notifications; enabling subscribes", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const name = await agentName(page);
    // The banner is mounted (and knows the server sends pushes) before the approval.
    await openBotSheet(page);
    await closeBotSheet(page);
    await expect(banner(page)).toHaveCount(0);

    await composer(page).fill("Run the probe command");
    await sendButton(page).click();
    await expect(approvalCard(page)).toBeVisible({ timeout: 20_000 });
    await expect(banner(page)).toBeVisible();
    await expect(banner(page).locator(".push-offer-text")).toHaveText(`Get a notification when ${name} needs you?`);
    await expect(banner(page).getByRole("button")).toHaveText(["Not now", "Enable notifications"]);

    const put = subscriptionPut(page);
    await banner(page).getByRole("button", { name: "Enable notifications" }).click();
    expect((await put).status()).toBe(204);
    await expect(banner(page)).toHaveCount(0);
    expect(await requests(page)).toBe(1);
  });

  test("a deep link jumps to its card", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await composer(page).fill("Run the probe command");
    await sendButton(page).click();
    await expect(approvalCard(page)).toBeVisible({ timeout: 20_000 });
    const rowId = await page.locator(".row-card", { has: approvalCard(page) }).getAttribute("data-id");
    expect(rowId).toBeTruthy();
    // A card row's id is "<promptId>#<state>".
    const id = rowId!.slice(0, rowId!.lastIndexOf("#"));

    await page.goto("/?agent=default&open=" + encodeURIComponent(id));
    await waitOnline(page);
    const row = page.locator(`.row-card[data-id="${rowId}"]`);
    await expect(row).toHaveClass(/is-flash/);
    expect(new URL(page.url()).search).toBe("");
  });
});
