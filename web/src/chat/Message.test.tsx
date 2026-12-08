// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message as Msg } from "../protocol";
import { applyLive, liveText, resetChat, upsert } from "../store/chat";
import { Message } from "./Message";

let host: HTMLElement;
let frames: FrameRequestCallback[];

function msg(over: Partial<Msg> = {}): Msg {
  return {
    id: "a1",
    agentId: "default",
    role: "agent",
    text: "",
    state: "complete",
    createdAt: "2026-12-08T10:00:00Z",
    ...over,
  };
}

function flushFrames() {
  const fs = frames;
  frames = [];
  act(() => fs.forEach((f) => f(0)));
}

beforeEach(() => {
  resetChat();
  host = document.createElement("div");
  document.body.appendChild(host);
  frames = [];
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => frames.push(f));
  vi.stubGlobal("cancelAnimationFrame", () => {});
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  vi.unstubAllGlobals();
});

describe("Message", () => {
  it("renders agent markdown and escapes raw html", () => {
    act(() => render(<Message msg={msg({ text: "**hi** <b>x</b>" })} />, host));
    expect(host.querySelector(".bubble-agent strong")?.textContent).toBe("hi");
    expect(host.querySelector(".bubble b")).toBeNull();
    expect(host.textContent).toContain("<b>x</b>");
  });

  it("renders user text as typed", () => {
    act(() => render(<Message msg={msg({ role: "user", text: "**a**\nb" })} />, host));
    const b = host.querySelector(".bubble-user")!;
    expect(b.querySelector("strong")).toBeNull();
    expect(b.textContent).toBe("**a**\nb");
  });

  it("re-renders streaming text at most once per frame", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => {
      applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "Hel" });
      applyLive({ agentId: "default", messageId: "a1", offset: 3, delta: "lo **wor" });
      applyLive({ agentId: "default", messageId: "a1", offset: 11, delta: "ld**" });
    });
    expect(frames).toHaveLength(1);
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("");
    flushFrames();
    expect(host.querySelector(".bubble strong")?.textContent).toBe("world");
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("Hello world");
    expect(liveText.get("a1")!.value).toBe("Hello **world**");
  });

  it("shows the final text once streaming completes", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "par" }));
    const done = msg({ text: "partial done" });
    act(() => render(<Message msg={done} />, host));
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("partial done");
    flushFrames(); // a stale frame must not bring the live text back
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("partial done");
  });

  it("shows tap to retry for a failed user message", () => {
    const onRetry = vi.fn();
    const m = msg({ role: "user", clientId: "c1", id: "u1", text: "hi", state: "failed" });
    act(() => render(<Message msg={m} onRetry={onRetry} />, host));
    const btn = host.querySelector<HTMLButtonElement>("button.retry")!;
    expect(btn.textContent).toContain("Tap to retry");
    act(() => btn.click());
    expect(onRetry).toHaveBeenCalledWith(m);
  });

  it("shows a friendly note for a failed agent reply", () => {
    act(() => render(<Message msg={msg({ text: "partial", state: "failed" })} />, host));
    expect(host.querySelector(".msg-failed")?.textContent).toMatch(/didn.t finish/i);
    expect(host.querySelector("button.retry")).toBeNull();
  });
});
