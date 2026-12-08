// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AnswerResult, Prompt } from "../protocol";
import { PromptCard, type PromptAnswer } from "./PromptCard";

let host: HTMLElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
});

function approval(over: Partial<Prompt> = {}): Prompt {
  return {
    id: "p:1",
    agentId: "default",
    kind: "approval",
    state: "open",
    createdAt: "2026-12-08T10:00:00Z",
    messageId: "a1",
    title: "Hermes wants to delete a folder",
    detail: "rm -rf build",
    cautious: false,
    choices: ["once", "always", "deny"],
    answer: "",
    ...over,
  };
}

function question(over: Partial<Prompt> = {}): Prompt {
  return {
    ...approval(),
    kind: "question",
    title: "Hermes has a question",
    detail: "",
    choices: undefined,
    questions: [{ id: "q0", text: "Which colour?", choices: ["red", "green", "blue"], recommended: 1, multi: false }],
    ...over,
  };
}

const buttons = () => [...host.querySelectorAll<HTMLButtonElement>("button")];
const button = (label: string) => buttons().find((b) => b.textContent?.trim() === label);
const click = (el: Element | undefined) => {
  if (!el) throw new Error("no such element");
  act(() => (el as HTMLElement).click());
};

function show(p: Prompt, online = true, result: AnswerResult = "resolved") {
  const onAnswer = vi.fn<(a: PromptAnswer) => Promise<AnswerResult>>(() => Promise.resolve(result));
  act(() => render(<PromptCard prompt={p} online={online} onAnswer={onAnswer} />, host));
  return onAnswer;
}

describe("PromptCard", () => {
  it("renders only the choices Hermes allows", () => {
    show(approval());
    expect(buttons().map((b) => b.textContent?.trim())).toEqual(["Allow once", "Don't allow", "Always allow"]);
    expect(host.textContent).toContain("Hermes wants to delete a folder");
    expect(host.querySelector("code")?.textContent).toBe("rm -rf build");
    expect(host.textContent).not.toContain("safety check");

    show(approval({ choices: ["once", "deny"], cautious: true }));
    expect(buttons().map((b) => b.textContent?.trim())).toEqual(["Allow once", "Don't allow"]);
    expect(host.querySelector(".prompt-card.is-cautious")).not.toBeNull();
    expect(host.textContent).toContain("Hermes's safety check advises against this.");
  });

  it("always allow sends without confirming", () => {
    const onAnswer = show(approval());
    click(button("Always allow"));
    expect(onAnswer).toHaveBeenCalledWith({ choice: "always" });
    // Feedback on the tapped button straight away.
    expect(button("Always allow")?.classList.contains("is-pending")).toBe(true);
    expect(buttons().every((b) => b.disabled)).toBe(true);
    expect(host.textContent).not.toMatch(/sure/i);
  });

  it("sends a single choice on tap and an open question as text", () => {
    let onAnswer = show(question());
    expect(host.querySelector(".prompt-badge")?.textContent).toBe("Recommended");
    expect(button("green")?.closest(".prompt-option")?.querySelector(".prompt-badge")).not.toBeNull();
    click(button("red"));
    expect(onAnswer).toHaveBeenCalledWith({ answers: [{ questionId: "q0", choices: ["red"] }] });

    onAnswer = show(question({ id: "p:2", questions: [{ id: "q0", text: "Your name?", recommended: -1, multi: false }] }));
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      field.value = "Zed";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    click(button("Send"));
    expect(onAnswer).toHaveBeenCalledWith({ answers: [{ questionId: "q0", other: "Zed" }] });

    onAnswer = show(question({ id: "p:3" }));
    click(button("Skip"));
    expect(onAnswer).toHaveBeenCalledWith({ answers: [{ questionId: "q0", skipped: true }] });
  });

  it("sends multi-select with other", () => {
    const onAnswer = show(
      question({
        questions: [{ id: "q0", text: "Which fruit?", choices: ["apple", "plum", "kiwi"], recommended: -1, multi: true }],
      }),
    );
    const boxes = [...host.querySelectorAll<HTMLInputElement>("input[type=checkbox]")];
    expect(boxes).toHaveLength(3);
    expect(button("Send")?.disabled).toBe(true);
    click(boxes[0]);
    click(boxes[2]);
    click(button("Other…"));
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      field.value = 'figs, "dried"';
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    click(button("Send"));
    expect(onAnswer).toHaveBeenCalledWith({
      answers: [{ questionId: "q0", choices: ["apple", "kiwi"], other: 'figs, "dried"' }],
    });
  });

  it("answers every question of a batch with one Send", () => {
    const onAnswer = show(
      question({
        questions: [
          { id: "q0", text: "Colour?", choices: ["red", "green"], recommended: -1, multi: false },
          { id: "q1", text: "Size?", choices: ["S", "M"], recommended: -1, multi: false },
        ],
      }),
    );
    click(button("green"));
    expect(onAnswer).not.toHaveBeenCalled();
    click(button("Send"));
    expect(onAnswer).toHaveBeenCalledWith({
      answers: [
        { questionId: "q0", choices: ["green"] },
        { questionId: "q1", skipped: true },
      ],
    });
  });

  it("a single-choice question takes an option or free text, not both", () => {
    const onAnswer = show(
      question({
        questions: [
          { id: "q0", text: "Colour?", choices: ["red", "green"], recommended: -1, multi: false },
          { id: "q1", text: "Size?", choices: ["S", "M"], recommended: -1, multi: false },
        ],
      }),
    );
    click(button("green"));
    click(buttons().filter((b) => b.textContent?.trim() === "Other…")[0]);
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      field.value = "teal";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    // Hermes gets one string for a single-choice question: the typed text wins.
    expect(button("green")?.classList.contains("is-picked")).toBe(false);
    click(button("S"));
    click(button("Send"));
    expect(onAnswer).toHaveBeenCalledWith({
      answers: [
        { questionId: "q0", other: "teal" },
        { questionId: "q1", choices: ["S"] },
      ],
    });
  });

  it("collapses after answering", () => {
    show(approval({ state: "answered", answer: "Allowed once" }));
    expect(buttons()).toHaveLength(0);
    expect(host.textContent).toContain("You allowed this once");
    expect(host.textContent).toContain("Hermes wants to delete a folder");

    show(question({ state: "answered", answer: "red" }));
    expect(buttons()).toHaveLength(0);
    expect(host.textContent).toContain("Answered: red");
    expect(host.textContent).toContain("Which colour?"); // a lone question names itself

    show(approval({ state: "expired" }));
    expect(host.textContent).toContain("Expired. Hermes didn't wait.");
    show(approval({ state: "cancelled" }));
    expect(host.textContent).toContain("Cancelled");
  });

  it("shows answered elsewhere", async () => {
    // Open while the answer is in flight; Hermes says another device was first.
    let finish!: (r: AnswerResult) => void;
    const onAnswer = vi.fn(() => new Promise<AnswerResult>((r) => (finish = r)));
    act(() => render(<PromptCard prompt={approval()} online onAnswer={onAnswer} />, host));
    click(button("Allow once"));
    await act(async () => finish("already_resolved"));
    expect(host.textContent).toContain("Answered on another device");
    expect(buttons()).toHaveLength(0);
    expect(host.textContent).not.toMatch(/error|couldn't/i);

    // And when the journaled state says so.
    act(() => render(<PromptCard prompt={approval({ state: "answered_elsewhere" })} online onAnswer={onAnswer} />, host));
    expect(host.textContent).toContain("Answered on another device");
    expect(buttons()).toHaveLength(0);
  });

  it("shows a failed send and lets you try again", async () => {
    const onAnswer = vi.fn(() => Promise.reject(new Error("Couldn't send your answer. Try again.")));
    act(() => render(<PromptCard prompt={approval()} online onAnswer={onAnswer} />, host));
    click(button("Don't allow"));
    await act(async () => {});
    expect(host.textContent).toContain("Couldn't send your answer. Try again.");
    expect(button("Don't allow")?.disabled).toBe(false);
  });

  it("disabled offline", () => {
    const onAnswer = show(approval(), false);
    expect(buttons().length).toBeGreaterThan(0);
    expect(buttons().every((b) => b.disabled)).toBe(true);
    expect(host.textContent).toContain("You're offline");
    click(button("Allow once"));
    expect(onAnswer).not.toHaveBeenCalled();

    show(question(), false);
    expect(buttons().every((b) => b.disabled)).toBe(true);
  });

  it("on-computer card has no buttons", () => {
    show({
      ...approval(),
      kind: "on_computer",
      title: "Hermes needs your computer password",
      detail: "Do this on the computer running Hermes.",
      choices: undefined,
    });
    expect(buttons()).toHaveLength(0);
    expect(host.querySelector("input, textarea")).toBeNull();
    expect(host.textContent).toContain("Hermes needs your computer password");
    expect(host.textContent).toContain("Do this on the computer running Hermes.");
  });
});
