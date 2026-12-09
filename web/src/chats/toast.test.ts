// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { toast } from "./toast";

afterEach(() => vi.useRealTimers());

describe("toast", () => {
  it("speaks through one live region that stays, its text set and then cleared", () => {
    vi.useFakeTimers();
    toast("Link copied");
    const region = document.querySelector(".chat-toast")!;
    expect(region.getAttribute("role")).toBe("status");
    expect(region.textContent).toBe("Link copied");
    toast("Chat archived");
    expect(document.querySelectorAll(".chat-toast")).toHaveLength(1);
    expect(document.querySelector(".chat-toast")).toBe(region);
    expect(region.textContent).toBe("Chat archived");
    // The first one's timer doesn't cut the second short.
    vi.advanceTimersByTime(2000);
    expect(region.textContent).toBe("Chat archived");
    vi.advanceTimersByTime(1000);
    expect(region.textContent).toBe("");
    expect(region.isConnected).toBe(true);
  });
});
