// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Message } from "../protocol";
import { ReportCard } from "./ReportCard";

const report = (over: Partial<Message> = {}): Message => ({
  id: "rep:adm-1",
  agentId: "default",
  role: "user",
  kind: "scheduled_report",
  title: "Plant watering",
  text: "## Garden\n- tomatoes: watered\n- basil: watered",
  state: "complete",
  createdAt: "2026-12-09T07:30:00.000Z",
  ...over,
});

let host: HTMLElement;
let restore: (() => void) | undefined;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  restore?.();
  restore = undefined;
});

/** Makes every element report a scrollHeight above its clientHeight (a body taller than the clamp). */
function tallBodies(): void {
  const proto = HTMLElement.prototype;
  const sh = Object.getOwnPropertyDescriptor(proto, "scrollHeight");
  const ch = Object.getOwnPropertyDescriptor(proto, "clientHeight");
  Object.defineProperty(proto, "scrollHeight", { configurable: true, get: () => 900 });
  Object.defineProperty(proto, "clientHeight", { configurable: true, get: () => 180 });
  restore = () => {
    if (sh) Object.defineProperty(proto, "scrollHeight", sh);
    else delete (proto as { scrollHeight?: number }).scrollHeight;
    if (ch) Object.defineProperty(proto, "clientHeight", ch);
    else delete (proto as { clientHeight?: number }).clientHeight;
  };
}

const toggle = () => host.querySelector<HTMLButtonElement>(".report-toggle");

describe("ReportCard", () => {
  it("shows the job title, the body as markdown and the footer", () => {
    act(() => render(<ReportCard msg={report()} />, host));
    expect(host.querySelector(".report-title")?.textContent).toBe("Plant watering");
    expect(host.querySelector(".report-body h2")?.textContent).toBe("Garden");
    expect(host.querySelector(".report-foot")?.textContent).toMatch(/^Scheduled job report · \d{2}:\d{2}$/);
    expect(host.textContent).not.toContain("[Cronjob");
  });

  it("has no toggle when the body fits", () => {
    act(() => render(<ReportCard msg={report()} />, host));
    expect(toggle()).toBeNull();
  });

  it("opens a body taller than the clamp, and stays open when remounted", () => {
    tallBodies();
    const msg = report({ id: "rep:tall" });
    act(() => render(<ReportCard msg={msg} />, host));
    expect(toggle()?.textContent).toBe("Show all");
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle()!.click());
    expect(toggle()?.textContent).toBe("Show less");
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector(".report-card.is-open")).not.toBeNull();

    act(() => render(null, host));
    act(() => render(<ReportCard msg={msg} />, host));
    expect(toggle()?.textContent).toBe("Show less");
    expect(host.querySelector(".report-card.is-open")).not.toBeNull();

    act(() => toggle()!.click());
    expect(toggle()?.textContent).toBe("Show all");
  });
});
