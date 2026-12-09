import path from "node:path";
import { expect, test, waitOnline } from "./fixtures";
import { RICH_HISTORY, RICH_LIVE, RICH_REFS } from "./global-setup";
import { FIXTURES } from "./server";

const FOOTER = /Scheduled job report · \d\d:\d\d/;

test.describe("scheduled report, live and silent", () => {
  test.use({ serverOptions: { recordings: [path.join(FIXTURES, RICH_LIVE)] } });

  test("shows one report card, no reply bubble, and opens it", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const card = page.locator("main.list .report-card");
    await expect(card).toHaveCount(1);
    await expect(card).toContainText("Plant watering");
    await expect(card.locator(".report-foot")).toHaveText(FOOTER);
    await expect(page.locator("main.list .bubble", { hasText: /NO_REPLY|SILENT/ })).toHaveCount(0);
    await expect(page.locator("main.list .bubble-agent")).toHaveCount(0);

    const before = (await card.boundingBox())!.height;
    await card.getByRole("button", { name: "Show all" }).click();
    await expect(card.getByRole("button", { name: "Show less" })).toBeVisible();
    await expect.poll(async () => (await card.boundingBox())!.height).toBeGreaterThan(before + 100);

    await page.reload();
    await waitOnline(page);
    await expect(page.locator("main.list .report-card")).toHaveCount(1);
    await expect(page.locator("main.list .report-card")).toContainText("Plant watering");
  });
});

test.describe("scheduled report from history", () => {
  test.use({ serverOptions: { recordings: [path.join(FIXTURES, RICH_HISTORY)] } });

  test("shows the report card, then the reply", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const card = page.locator("main.list .report-card");
    await expect(card).toHaveCount(1);
    await expect(card).toContainText("Plant watering");
    await expect(card.locator(".report-foot")).toHaveText(FOOTER);
    const reply = page.locator("main.list .bubble-agent", { hasText: "Watered everything." });
    await expect(reply).toHaveCount(1);
    // The card comes first.
    const rows = page.locator("main.list .row");
    const order = await rows.evaluateAll((els) =>
      els.map((e) => (e.querySelector(".report-card") ? "report" : e.textContent?.includes("Watered everything.") ? "reply" : "")),
    );
    expect(order.filter(Boolean)).toEqual(["report", "reply"]);
    await expect(page.locator("body")).not.toContainText("[Cronjob");
  });
});

test.describe("ref chips", () => {
  test.use({ serverOptions: { recordings: [path.join(FIXTURES, RICH_REFS)] } });

  test("shows @session, @file and @url refs as chips, never in code", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    const list = page.locator("main.list");
    const session = list.locator(".ref-chip.ref-session");
    await expect(session).toHaveText("Trip planning");
    await expect(session).not.toHaveAttribute("href");
    // A served profile's chat: a button that opens it.
    await expect(list.locator("button.ref-chip.ref-session")).toHaveAttribute("data-session", "x1");
    const file = list.locator(".ref-chip.ref-file");
    await expect(file).toHaveText("today.md");
    await expect(file).toHaveAttribute("title", "/home/u/notes/today.md");
    const url = list.locator(".bubble-user a.ref-chip.ref-url");
    await expect(url).toHaveAttribute("href", "https://example.com/trip");
    await expect(list.locator("code", { hasText: "@file:/not/a/chip.txt" })).toHaveCount(1);
    await expect(list.locator("code", { hasText: "@file:/keep/me.txt" })).toHaveCount(1);
    await expect(page.locator(".ref-chip")).toHaveCount(3);
  });

  test("chip text sits on the line's baseline", async ({ page }) => {
    await page.goto("/");
    await waitOnline(page);
    await expect(page.locator(".ref-chip")).toHaveCount(3);
    // An empty inline-block's bottom edge is the baseline of the line it sits
    // on, so one probe beside each chip and one beside its text give both baselines.
    const offsets = await page.locator(".ref-chip").evaluateAll((chips) =>
      chips.map((chip) => {
        const probe = () => {
          const p = document.createElement("span");
          p.style.display = "inline-block";
          return p;
        };
        const outside = probe();
        const inside = probe();
        chip.before(outside);
        const text = document.createTreeWalker(chip, NodeFilter.SHOW_TEXT).nextNode()!;
        text.parentNode!.insertBefore(inside, text);
        const d = inside.getBoundingClientRect().bottom - outside.getBoundingClientRect().bottom;
        outside.remove();
        inside.remove();
        return Math.abs(d);
      }),
    );
    for (const d of offsets) expect(d).toBeLessThan(1);
  });
});
