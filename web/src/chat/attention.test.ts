import { describe, expect, it } from "vitest";
import type { Prompt } from "../protocol";
import { attentionOf } from "./attention";
import { task } from "./testTask";

const prompt = (id: string, state: Prompt["state"]): Prompt => ({
  id,
  agentId: "default",
  kind: "approval",
  state,
  createdAt: "2026-12-08T10:00:00Z",
  messageId: "",
  title: id,
  detail: "",
  cautious: false,
  answer: "",
});

describe("attentionOf", () => {
  it("counts open prompts and live tasks, checklist turns included", () => {
    expect(
      attentionOf(
        [prompt("p:1", "open"), prompt("p:2", "answered"), prompt("p:3", "open")],
        [
          task({ id: "t:1" }),
          task({ id: "t:2", state: "needs_you" }),
          task({ id: "t:3", kind: "turn" }),
          task({ id: "t:4", state: "done" }),
        ],
      ),
    ).toEqual({ needsYou: 2, running: 3 });
    expect(attentionOf([], [])).toEqual({ needsYou: 0, running: 0 });
  });
});
