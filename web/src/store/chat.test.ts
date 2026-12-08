import { describe, expect, it, vi } from "vitest";
import type { Message } from "../protocol";
import {
  applyLive,
  awaitingReply,
  clearAwaiting,
  jumpRequest,
  markAwaiting,
  messages,
  requestJump,
  resetChat,
  setStatus,
  streaming,
  TYPING_HOLD_MS,
  typingAfter,
  upNext,
  upsert,
} from "./chat";

const um = (id: string, sec: number, state: Message["state"], agentId = "default"): Message => ({
  id,
  agentId,
  role: "user",
  text: id,
  state,
  createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString(),
});

describe("upNext", () => {
  it("lists queued and steering user messages oldest first, and drops them once complete or cancelled", () => {
    resetChat();
    const list = upNext("default");
    upsert(um("a", 3, "queued"));
    upsert(um("b", 1, "queued"));
    upsert(um("c", 2, "complete"));
    upsert(um("x", 4, "queued", "other"));
    expect(list.value.map((m) => m.id)).toEqual(["b", "a"]);
    upsert(um("b", 1, "steering"));
    expect(list.value.map((m) => [m.id, m.state])).toEqual([
      ["b", "steering"],
      ["a", "queued"],
    ]);
    upsert(um("b", 1, "complete"));
    upsert(um("a", 3, "cancelled"));
    expect(list.value).toEqual([]);
    expect(messages.value.get("default")).toHaveLength(3);
  });
});

describe("upsert", () => {
  it("moves a message whose time changed (a waiting message sent later)", () => {
    resetChat();
    upsert(um("ask", 1, "complete"));
    upsert(um("steer", 2, "steering"));
    upsert({ ...um("reply", 3, "complete"), role: "agent" });
    // Re-stamped when the turn took it: after the reply it steered.
    upsert(um("steer", 9, "complete"));
    expect(messages.value.get("default")!.map((m) => m.id)).toEqual(["ask", "reply", "steer"]);
  });
});

describe("awaiting a reply", () => {
  it("is cleared by the agent's reply, not by an agent notice (a summarized history marker)", () => {
    resetChat();
    markAwaiting("default");
    upsert({ ...um("r:7", 1, "complete"), role: "agent", kind: "notice", text: "Earlier conversation summarized" });
    expect(awaitingReply.value.has("default")).toBe(true);
    upsert({ ...um("a:1", 2, "streaming"), role: "agent", text: "" });
    expect(awaitingReply.value.has("default")).toBe(false);
  });
});

describe("streaming", () => {
  it("is true while any reply streams in", () => {
    resetChat();
    expect(streaming.value).toBe(false);
    applyLive({ agentId: "default", messageId: "r1", offset: 0, delta: "Hel" });
    expect(streaming.value).toBe(true);
    upsert({ ...um("r1", 1, "complete"), role: "agent" });
    expect(streaming.value).toBe(false);
    upsert({ ...um("r2", 2, "streaming"), role: "agent" });
    expect(streaming.value).toBe(true);
    resetChat();
    expect(streaming.value).toBe(false);
  });
});

describe("typingAfter", () => {
  it("follows the user's message while a reply is awaited, and holds through a quiet status", () => {
    vi.useFakeTimers();
    try {
      resetChat();
      const typing = typingAfter("default");
      upsert(um("ask", 1, "complete"));
      expect(typing.value).toBeNull();
      setStatus("default", "Thinking…");
      expect(typing.value).toBe("ask");
      setStatus("default", "");
      expect(typing.value).toBe("ask");
      vi.advanceTimersByTime(TYPING_HOLD_MS);
      expect(typing.value).toBeNull();
      setStatus("default", "Typing…");
      expect(typing.value).toBe("ask");
      upsert({ ...um("reply", 2, "streaming"), role: "agent" });
      expect(typing.value).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("is null once the reply ends silent, though the hold has time left", () => {
    vi.useFakeTimers();
    try {
      resetChat();
      const typing = typingAfter("default");
      upsert(um("ask", 1, "complete"));
      markAwaiting("default");
      expect(typing.value).toBe("ask");
      upsert({ ...um("a:1", 2, "streaming"), role: "agent" });
      expect(typing.value).toBeNull();
      upsert({ ...um("a:1", 2, "silent"), role: "agent", text: "" });
      setStatus("default", "");
      expect(typing.value).toBeNull();
      setStatus("default", "Thinking…");
      expect(typing.value).toBeNull();
      upsert(um("next", 3, "complete"));
      expect(typing.value).toBe("next");
    } finally {
      vi.useRealTimers();
    }
  });

  it("is null after a failed or waiting message", () => {
    resetChat();
    const typing = typingAfter("default");
    markAwaiting("default");
    upsert(um("x", 1, "failed"));
    expect(typing.value).toBeNull();
    upsert(um("y", 2, "complete"));
    expect(typing.value).toBe("y");
    upsert(um("z", 3, "queued"));
    expect(typing.value).toBe("y");
    clearAwaiting("default");
  });
});

describe("requestJump", () => {
  it("counts every request, so jumping to the same item again still moves the list", () => {
    resetChat();
    requestJump("p:1");
    requestJump("p:1");
    expect(jumpRequest.value).toEqual({ id: "p:1", n: 2 });
    resetChat();
    expect(jumpRequest.value).toBeUndefined();
  });
});
