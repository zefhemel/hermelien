import { beforeEach, describe, expect, it } from "vitest";
import type { Message, Prompt } from "../protocol";
import { errorCopy } from "../chat/copy";
import { resetChat } from "../store/chat";
import { offlineConn, SyncError, type Requests } from "./actions";
import { answerPrompt, answerSummary, queueAction, taskAction } from "./cardActions";
import { task } from "../chat/testTask";

const um = (id: string, sec: number, state: Message["state"], agentId = "default"): Message => ({
  id,
  agentId,
  role: "user",
  text: id,
  state,
  createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString(),
});

beforeEach(() => resetChat());

describe("queueAction", () => {
  it("sends one frame per call with a fresh clientId", async () => {
    const sent: unknown[] = [];
    const conn = {
      request: async (f: unknown) => {
        sent.push(f);
        return "done";
      },
    } as unknown as Requests;
    const m = um("m1", 1, "queued");
    await queueAction(conn, m, "steer");
    await queueAction(conn, m, "cancel");
    expect(sent).toHaveLength(2);
    const [a, b] = sent as { t: string; clientId: string; agentId: string; messageId: string; action: string }[];
    expect(a).toMatchObject({ t: "queueAction", agentId: "default", messageId: "m1", action: "steer" });
    expect(b).toMatchObject({ t: "queueAction", messageId: "m1", action: "cancel" });
    expect(a.clientId).not.toBe(b.clientId);
  });

  it("rejects when offline", async () => {
    const err = await queueAction(offlineConn, um("m1", 1, "queued"), "cancel").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SyncError);
    expect(err).toMatchObject({ code: "offline" });
    expect(errorCopy(err, "x")).toBe("You're offline");
  });

  it("refuses with the result when Hermes says started or unavailable", async () => {
    for (const [result, copy] of [
      ["started", "It already started."],
      ["unavailable", "It can't take that right now."],
    ]) {
      const conn = { request: async () => result } as unknown as Requests;
      const err = await queueAction(conn, um("m1", 1, "queued"), "steer").catch((e: unknown) => e);
      expect(err).toMatchObject({ code: "refused", result });
      expect(errorCopy(err, "x")).toBe(copy);
    }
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

describe("actions in another chat", () => {
  it("carry the chat's sessionId: an answer, a task action and a queue action", async () => {
    const sent: Record<string, unknown>[] = [];
    const conn = {
      request: async (f: Record<string, unknown>) => {
        sent.push(f);
        return f.t === "answer" ? "resolved" : undefined;
      },
    } as unknown as Requests;
    await answerPrompt(conn, { ...p, sessionId: "s2" }, { answers: [] });
    await taskAction(conn, task({ sessionId: "s2" }), "stop");
    await queueAction(conn, { ...um("m1", 1, "queued"), sessionId: "s2" }, "cancel");
    expect(sent.map((f) => [f.t, f.sessionId])).toEqual([
      ["answer", "s2"],
      ["task", "s2"],
      ["queueAction", "s2"],
    ]);
    // The Bot Chat's leave it out.
    await taskAction(conn, task(), "stop");
    expect(sent[3].sessionId).toBeUndefined();
  });
});
