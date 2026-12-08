import { afterEach, describe, expect, it, vi } from "vitest";
import type { Message } from "../protocol";
import { messages, resetChat, upsert } from "../store/chat";
import { canLoadOlder, hasMore, loadOlder, PAGE, resetHistory, RETRY_MS } from "./history";

const m = (id: string, sec: number): Message => ({
  id,
  agentId: "a",
  role: "user",
  text: id,
  state: "complete",
  createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString(),
});

afterEach(() => {
  resetChat();
  resetHistory();
  vi.useRealTimers();
});

describe("loadOlder", () => {
  it("does nothing until there is a message to page back from", async () => {
    const fetchPage = vi.fn(async () => [m("o", 1)]);
    expect(canLoadOlder("a")).toBe(false);
    expect(await loadOlder("a", fetchPage)).toBe(0);
    expect(fetchPage).not.toHaveBeenCalled();
  });

  it("prepends the page before the oldest message, and stops once a page adds nothing", async () => {
    upsert(m("n", 10));
    const fetchPage = vi.fn(async () => [m("o1", 1), m("o2", 2)]);
    expect(await loadOlder("a", fetchPage)).toBe(2);
    expect(fetchPage).toHaveBeenCalledWith("a", "n", PAGE);
    expect(messages.value.get("a")!.map((x) => x.id)).toEqual(["o1", "o2", "n"]);
    expect(hasMore("a")).toBe(true);
    expect(await loadOlder("a", fetchPage)).toBe(0);
    expect(hasMore("a")).toBe(false);
    expect(canLoadOlder("a")).toBe(false);
  });

  it("waits RETRY_MS after a failure, and fetches one page at a time", async () => {
    vi.useFakeTimers();
    upsert(m("n", 10));
    let fail = true;
    const fetchPage = vi.fn(async () => {
      if (fail) throw new Error("down");
      return [m("o", 1)];
    });
    expect(await loadOlder("a", fetchPage)).toBe(0);
    expect(canLoadOlder("a")).toBe(false);
    vi.advanceTimersByTime(RETRY_MS);
    fail = false;
    const p = loadOlder("a", fetchPage);
    expect(canLoadOlder("a")).toBe(false);
    expect(await p).toBe(1);
    expect(fetchPage).toHaveBeenCalledTimes(2);
  });
});
