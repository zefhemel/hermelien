import { describe, expect, it } from "vitest";
import type { Prompt } from "../protocol";
import type { AckFrame, Message } from "../protocol";
import {
  answerSummary,
  messages,
  queueAction,
  releaseRequester,
  resetChat,
  setRequester,
  upNext,
  upsert,
  type Requester,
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

describe("queueAction", () => {
  it("sends one frame per call with a fresh clientId", async () => {
    resetChat();
    const sent: unknown[] = [];
    const r: Requester = async (f) => {
      sent.push(f);
      return { t: "ack", clientId: f.clientId, messageId: "" } as AckFrame;
    };
    setRequester(r);
    const m = um("m1", 1, "queued");
    await queueAction(m, "steer");
    await queueAction(m, "cancel");
    expect(sent).toHaveLength(2);
    const [a, b] = sent as { t: string; clientId: string; agentId: string; messageId: string; action: string }[];
    expect(a).toMatchObject({ t: "queueAction", agentId: "default", messageId: "m1", action: "steer" });
    expect(b).toMatchObject({ t: "queueAction", messageId: "m1", action: "cancel" });
    expect(a.clientId).not.toBe(b.clientId);
    releaseRequester(r);
  });

  it("rejects when offline", async () => {
    resetChat();
    await expect(queueAction(um("m1", 1, "queued"), "cancel")).rejects.toThrow("You're offline");
  });
});

const p: Prompt = {
  id: "p:1",
  agentId: "default",
  kind: "question",
  state: "open",
  createdAt: "2026-12-08T10:00:00Z",
  messageId: "",
  title: "Hermes has 3 questions",
  detail: "",
  cautious: false,
  answer: "",
  questions: [
    { id: "q0", text: "Colour?", choices: ["red", "green"], recommended: -1, multi: false },
    { id: "q1", text: "Fruit?", choices: ["apple", "plum"], recommended: -1, multi: true },
    { id: "q2", text: "Size?", choices: ["S", "M"], recommended: -1, multi: false },
  ],
};

describe("answerSummary", () => {
  // Must read like the server's journaled summary (internal/translate questionAnswers).
  it("matches the server's summary", () => {
    expect(answerSummary(p, { choice: "once" })).toBe("Allowed once");
    expect(
      answerSummary(p, {
        answers: [
          { questionId: "q0", choices: ["red"], other: " teal " },
          { questionId: "q1", choices: ["apple", "plum"], other: 'figs, "dried"' },
          { questionId: "q2", skipped: true },
        ],
      }),
    ).toBe('teal; apple, plum, figs, "dried"; skipped');
  });
});
