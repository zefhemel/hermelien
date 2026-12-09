// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message as Msg } from "../protocol";
import { applyLive, liveText, resetChat, setStatus, upsert } from "../store/chat";
import { cardModule, loadCards } from "./lazyCards";
import { Message } from "./Message";
import { RefText } from "./RefText";

const { apiFetch } = vi.hoisted(() => ({ apiFetch: vi.fn() }));
vi.mock("../api", async (orig) => ({ ...(await orig<typeof import("../api")>()), apiFetch }));
vi.mock("./lazyCards", async (orig) => {
  const m = await orig<typeof import("./lazyCards")>();
  return { ...m, loadCards: vi.fn(m.loadCards) };
});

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

function flushAllFrames() {
  for (let n = 0; n < 1000 && frames.length > 0; n++) flushFrames();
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

  it("schedules at most one frame for a burst of deltas, then reveals it all", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => {
      applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "Hel" });
      applyLive({ agentId: "default", messageId: "a1", offset: 3, delta: "lo **wor" });
      applyLive({ agentId: "default", messageId: "a1", offset: 11, delta: "ld**" });
    });
    expect(frames).toHaveLength(1);
    flushAllFrames();
    expect(host.querySelector(".bubble strong")?.textContent).toBe("world");
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("Hello world");
    expect(liveText.get("a1")!.value).toBe("Hello **world**");
  });

  it("re-renders only the growing end of a long streaming reply, not its settled blocks", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    const first = "# Otters\n\nOtters are playful.\n\n";
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: first + "They swim" }));
    flushAllFrames();
    const h1 = host.querySelector(".bubble h1")!;
    const p1 = host.querySelector(".bubble p")!;
    expect(h1.textContent).toBe("Otters");
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: first.length + 9, delta: " and dive." }));
    flushAllFrames();
    // The settled blocks are the very same nodes: not rebuilt every frame.
    expect(host.querySelector(".bubble h1")).toBe(h1);
    expect(host.querySelector(".bubble p")).toBe(p1);
    expect(host.querySelector(".bubble")!.textContent).toContain("They swim and dive.");
    act(() => render(<Message msg={msg({ text: first + "They swim and dive." })} />, host));
    flushAllFrames();
    expect(host.querySelector(".bubble h1")).toBe(h1);
  });

  it("reveals a burst over several frames, not in one", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "word ".repeat(60) }));
    flushFrames();
    const after1 = host.querySelector(".bubble")!.textContent!.trim().length;
    expect(after1).toBeGreaterThan(0);
    expect(after1).toBeLessThan(300);
    flushAllFrames();
    expect(host.querySelector(".bubble")!.textContent!.trim().length).toBe(299);
  });

  it("shows typing dots while a reply has no text yet", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    expect(host.querySelector(".typing")).not.toBeNull();
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "Hi" }));
    flushAllFrames();
    expect(host.querySelector(".typing")).toBeNull();
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("Hi");
  });

  it("keeps typing dots while a reply streams only a silence marker", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    for (const [offset, delta] of [[0, "NO"], [2, "_REP"], [6, "LY"]] as const) {
      act(() => applyLive({ agentId: "default", messageId: "a1", offset, delta }));
      flushAllFrames();
      expect(host.querySelector(".typing")).not.toBeNull();
      expect(host.querySelector(".bubble-agent:not(.typing)")).toBeNull();
    }
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 8, delta: " — kidding, here it is." }));
    flushAllFrames();
    expect(host.querySelector(".typing")).toBeNull();
    expect(host.querySelector(".bubble")!.textContent).toContain("kidding");
  });

  it("shows a streaming [SILENT] as typing dots", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "[SILEN" }));
    flushAllFrames();
    expect(host.querySelector(".typing")).not.toBeNull();
  });

  it("keeps revealing after completion and ends on the final text", () => {
    const m = msg({ state: "streaming", text: "" });
    upsert(m);
    act(() => render(<Message msg={m} />, host));
    act(() => applyLive({ agentId: "default", messageId: "a1", offset: 0, delta: "par" }));
    const done = msg({ text: "partial done" });
    act(() => render(<Message msg={done} />, host));
    flushAllFrames();
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("partial done");
    flushFrames(); // a stale frame must not bring the live text back
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("partial done");
  });

  it("shows history in full at once", () => {
    act(() => render(<Message msg={msg({ text: "an old reply" })} />, host));
    expect(host.querySelector(".bubble")!.textContent!.trim()).toBe("an old reply");
    expect(frames).toHaveLength(0);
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

  it("shows the same note for a failed reply loaded from history, under Hermes's own text", () => {
    const text = "Sorry, this reply ran into a problem.";
    act(() => render(<Message msg={msg({ id: "r:20", text, state: "failed" })} />, host));
    expect(host.querySelector(".msg-failed")?.textContent).toBe("This reply didn't finish.");
    expect(host.textContent).toContain(text);
    expect(host.querySelector("button.retry")).toBeNull();
  });

  it("shows a friendly note for a failed agent reply", () => {
    act(() => render(<Message msg={msg({ text: "partial", state: "failed" })} />, host));
    expect(host.querySelector(".msg-failed")?.textContent).toMatch(/didn.t finish/i);
    expect(host.querySelector("button.retry")).toBeNull();
  });
});

describe("Message activity", () => {
  const steps: Msg["activity"] = [
    { id: "t1", tool: "web_search", state: "done", durationMs: 2100 },
    { id: "t2", tool: "terminal", detail: "date", state: "running" },
  ];

  it("shows what the agent is doing under a reply in progress", () => {
    act(() => render(<Message msg={msg({ state: "streaming", activity: steps })} />, host));
    expect(host.querySelector(".typing")).not.toBeNull();
    const line = host.querySelector(".activity-line")!;
    // The command itself is machinery: never shown (spec: no machinery leaks).
    expect(line.textContent).toBe("Running a command");
    expect(line.querySelector("code")).toBeNull();
    expect(line.classList.contains("is-running")).toBe(true);
    expect(host.querySelector(".activity-chip")).toBeNull();
  });

  it("shows a question or a helper's goal as text, not as code", () => {
    const asking: Msg["activity"] = [{ id: "q1", tool: "clarify", detail: "Pick a colour", state: "running" }];
    act(() => render(<Message msg={msg({ id: "a-ask", state: "streaming", activity: asking })} />, host));
    const line = host.querySelector(".activity-line")!;
    expect(line.textContent).toBe("Asking youPick a colour");
    expect(line.querySelector("code")).toBeNull();
    expect(line.querySelector(".activity-detail.is-text")?.textContent).toBe("Pick a colour");
  });

  it("puts the summary above the reply as soon as its text starts", () => {
    act(() => render(<Message msg={msg({ id: "a-live", state: "streaming", text: "Hi", activity: steps })} />, host));
    flushAllFrames();
    expect(host.querySelector(".activity-chip")).not.toBeNull();
    // The running step still shows under the text.
    expect(host.querySelector(".activity-line")?.textContent).toBe("Running a command");
  });

  it("folds into a summary above the finished reply that opens on tap", () => {
    const done = steps.map((s) => ({ ...s, state: "done" as const }));
    act(() => render(<Message msg={msg({ id: "a-sum", text: "ok", activity: done })} />, host));
    expect(host.querySelector(".activity-line")).toBeNull();
    const chip = host.querySelector<HTMLButtonElement>(".activity-chip")!;
    expect(chip.textContent).toBe("Used 2 tools2.1s");
    expect(chip.getAttribute("aria-expanded")).toBe("false");
    act(() => chip.click());
    const items = [...host.querySelectorAll(".activity-list li")].map((li) => li.textContent);
    expect(items).toEqual(["Searched the web2.1s", "Ran a command"]);
    expect(host.querySelector(".activity-list code")).toBeNull();
    // Stays open when the row remounts (scrolled away and back).
    act(() => render(null, host));
    act(() => render(<Message msg={msg({ id: "a-sum", text: "ok", activity: done })} />, host));
    expect(host.querySelector(".activity-list")).not.toBeNull();
  });

  it("summarizes a reply loaded from history, whose steps have no times", () => {
    const history: Msg["activity"] = [
      { id: "c1", tool: "terminal", detail: "ls", state: "done" },
      { id: "c2", tool: "clarify", detail: "Which day?", state: "done" },
    ];
    act(() => render(<Message msg={msg({ id: "r:5", text: "Done.", activity: history })} />, host));
    expect(host.querySelector(".activity-line")).toBeNull();
    const chip = host.querySelector<HTMLButtonElement>(".activity-chip")!;
    expect(chip.textContent).toBe("Used 2 tools");
    act(() => chip.click());
    const items = [...host.querySelectorAll(".activity-list li")].map((li) => li.textContent);
    expect(items).toEqual(["Ran a command", "Asked youWhich day?"]);
  });

  it("shows nothing extra for replies without activity", () => {
    act(() => render(<Message msg={msg({ text: "plain" })} />, host));
    expect(host.querySelector(".activity, .activity-line")).toBeNull();
  });
});

describe("Message thinking line", () => {
  it("shows Hermes's thinking line instead of the dots, and dots for generic statuses", () => {
    act(() => setStatus("default", "(⌐■_■) cogitating…"));
    act(() => render(<Message msg={msg({ state: "streaming" })} />, host));
    expect(host.querySelector(".thinking")?.textContent).toBe("(⌐■_■) cogitating…");
    expect(host.querySelector(".typing")).toBeNull();
    act(() => setStatus("default", "Thinking…"));
    expect(host.querySelector(".thinking")).toBeNull();
    expect(host.querySelector(".typing")).not.toBeNull();
  });
});

describe("Message ref chips", () => {
  const flush = () => act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  });

  beforeEach(() => {
    apiFetch.mockReset();
    vi.mocked(loadCards).mockClear();
  });

  it("never loads the cards chunk for a message without refs", () => {
    cardModule.value = null;
    act(() => render(<Message msg={msg({ text: "plain **words**, see `code`" })} />, host));
    act(() => render(<Message msg={msg({ id: "u0", role: "user", text: "plain words" })} />, host));
    expect(loadCards).not.toHaveBeenCalled();
  });

  it("loads the cards chunk for a message with refs, then shows the chip", async () => {
    cardModule.value = null;
    apiFetch.mockReturnValue(new Promise(() => {}));
    act(() => render(<Message msg={msg({ text: "see @file:/x/y.txt" })} />, host));
    expect(loadCards).toHaveBeenCalled();
    await act(() => loadCards());
    expect(host.querySelector(".ref-chip.ref-file")?.textContent).toBe("y.txt");
  });

  it("shows a session chip, then its title once fetched", async () => {
    await loadCards();
    let answer!: (v: unknown) => void;
    apiFetch.mockReturnValue(new Promise((r) => (answer = r)));
    act(() => render(<Message msg={msg({ text: "Earlier, in @session:default/9f3a2c11." })} />, host));
    const chip = () => host.querySelector(".ref-chip.ref-session")!;
    expect(chip().textContent).toBe("Session · 9f3a2c");
    expect(chip().closest("a, button")).toBeNull();
    expect(apiFetch).toHaveBeenCalledTimes(1);
    expect(apiFetch.mock.calls[0][0]).toBe("/api/sessions/title?agentId=default&ref=default%2F9f3a2c11");
    answer({ title: "Trip planning" });
    await flush();
    expect(chip().textContent).toBe("Trip planning");
    expect(chip().getAttribute("title")).toBe("default/9f3a2c11");
  });

  it("asks for a title once, caches an empty one, and retries after a network error", async () => {
    await loadCards();
    apiFetch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    const text = "in @session:default/aa11bb22";
    act(() => render(<Message msg={msg({ text })} />, host));
    await flush();
    expect(apiFetch).toHaveBeenCalledTimes(1);
    apiFetch.mockResolvedValueOnce({ title: "" });
    act(() => render(null, host));
    act(() => render(<Message msg={msg({ id: "a2", text })} />, host));
    await flush();
    expect(apiFetch).toHaveBeenCalledTimes(2);
    act(() => render(null, host));
    act(() => render(<Message msg={msg({ id: "a3", text })} />, host));
    await flush();
    expect(apiFetch).toHaveBeenCalledTimes(2);
    expect(host.querySelector(".ref-session")?.textContent).toBe("Session · aa11bb");
  });

  it("shows a url chip in a user message", async () => {
    await loadCards();
    act(() => render(<Message msg={msg({ id: "u1", role: "user", text: "plan for @url:https://example.com/trip" })} />, host));
    const a = host.querySelector<HTMLAnchorElement>(".bubble-user a.ref-chip.ref-url")!;
    expect(a.getAttribute("href")).toBe("https://example.com/trip");
    expect(a.textContent).toBe("example.com/trip");
    expect(host.querySelector(".bubble-user")!.textContent).toBe("plan for example.com/trip");
  });
});

describe("RefText", () => {
  it("makes chips outside backtick spans and shows the rest as typed", () => {
    act(() => render(<RefText text={"look @url:https://a.example and `@file:/z`"} agentId="default" />, host));
    expect(host.querySelectorAll(".ref-chip")).toHaveLength(1);
    expect(host.querySelector("a.ref-chip.ref-url")?.getAttribute("href")).toBe("https://a.example");
    expect(host.querySelector("code")?.textContent).toBe("`@file:/z`");
    expect(host.textContent).toBe("look a.example and `@file:/z`");
  });

  it("makes no chip inside a fence", () => {
    act(() => render(<RefText text={"```\n@file:/a\n```\nthen @file:/b"} agentId="default" />, host));
    expect(host.querySelectorAll(".ref-chip")).toHaveLength(1);
    expect(host.querySelector(".ref-chip")?.textContent).toBe("b");
    expect(host.querySelector(".ref-chip > .ref-label")?.textContent).toBe("b");
  });
});
