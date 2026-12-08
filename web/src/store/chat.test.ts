import { describe, expect, it } from "vitest";
import type { Prompt } from "../protocol";
import { answerSummary } from "./chat";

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
