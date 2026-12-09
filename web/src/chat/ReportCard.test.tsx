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
  const prev = restore;
  restore = () => {
    prev?.();
    if (sh) Object.defineProperty(proto, "scrollHeight", sh);
    else delete (proto as { scrollHeight?: number }).scrollHeight;
    if (ch) Object.defineProperty(proto, "clientHeight", ch);
    else delete (proto as { clientHeight?: number }).clientHeight;
  };
}

const toggle = () => host.querySelector<HTMLButtonElement>(".report-toggle");

/** Replaces ResizeObserver with one whose callbacks the test fires; returns the fire function. */
function fakeResizeObserver(): () => void {
  const real = globalThis.ResizeObserver;
  const live = new Set<() => void>();
  class Fake {
    private readonly fire: () => void;
    constructor(cb: ResizeObserverCallback) {
      this.fire = () => cb([], this as unknown as ResizeObserver);
    }
    observe() {
      live.add(this.fire);
    }
    unobserve() {
      live.delete(this.fire);
    }
    disconnect() {
      live.delete(this.fire);
    }
  }
  globalThis.ResizeObserver = Fake as unknown as typeof ResizeObserver;
  const prev = restore;
  restore = () => {
    prev?.();
    globalThis.ResizeObserver = real;
  };
  return () => live.forEach((f) => f());
}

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

  it("measures again when the body is resized, so a body that wraps past the clamp gets a toggle", () => {
    const resize = fakeResizeObserver();
    act(() => render(<ReportCard msg={report({ id: "rep:narrowed" })} />, host));
    expect(toggle()).toBeNull();
    expect(host.querySelector(".report-card.is-clamped")).toBeNull();

    // The window narrows: the same body now wraps past 8 lines.
    tallBodies();
    act(() => resize());
    expect(toggle()?.textContent).toBe("Show all");
    expect(host.querySelector(".report-card.is-clamped")).not.toBeNull();
  });
});

describe("ReportCard refs", () => {
  it("shows a ref in the body as a chip, as in a reply", () => {
    act(() => render(<ReportCard msg={report({ text: "Saved to @file:/tmp/garden/log.md" })} />, host));
    expect(host.querySelector(".report-body .ref-chip.ref-file")?.textContent).toBe("log.md");
  });
});
