import { describe, expect, it } from "vitest";
import type { Message, Prompt } from "../protocol";
import {
  Calibration,
  NOTICE_HEIGHT,
  estimateHeight,
  estimateItem,
  estimatePromptHeight,
  estimateReportHeight,
  estimateTaskHeight,
  openReports,
} from "./estimate";
import { task } from "./testTask";

const m = (role: "user" | "agent", text: string): Message => ({
  id: "x",
  agentId: "default",
  role,
  text,
  state: "complete",
  createdAt: "2026-12-08T10:00:00Z",
});

describe("estimateHeight", () => {
  it("one short line is about one line tall", () => {
    const h = estimateHeight(m("agent", "pong"), 375);
    expect(h).toBeGreaterThan(35);
    expect(h).toBeLessThan(60);
  });

  it("grows with text length and shrinks with width", () => {
    const long = "word ".repeat(300);
    const narrow = estimateHeight(m("agent", long), 375);
    const wide = estimateHeight(m("agent", long), 1200);
    expect(narrow).toBeGreaterThan(400);
    expect(wide).toBeLessThan(narrow);
  });

  it("counts code blocks, tables, lists and headings", () => {
    const md = [
      "## Making tea",
      "",
      "- Boil water",
      "- Steep",
      "",
      "| Tea | Time |",
      "| --- | --- |",
      "| Green | 3 |",
      "| Black | 5 |",
      "",
      "```",
      "a",
      "b",
      "c",
      "```",
    ].join("\n");
    const h = estimateHeight(m("agent", md), 375);
    // heading ~36 + list 45 + table 108 + code 84 + gaps + chrome ≈ 310
    expect(h).toBeGreaterThan(240);
    expect(h).toBeLessThan(380);
  });

  it("multi-line user text counts each line", () => {
    expect(estimateHeight(m("user", "a\nb\nc"), 375)).toBeGreaterThan(estimateHeight(m("user", "abc"), 375) + 40);
  });
});

describe("Calibration", () => {
  it("moves toward the measured ratio, clamped", () => {
    const c = new Calibration();
    for (let i = 0; i < 100; i++) c.observe("agent", 100, 130);
    expect(c.factor("agent")).toBeGreaterThan(1.25);
    expect(c.factor("agent")).toBeLessThan(1.31);
    for (let i = 0; i < 200; i++) c.observe("user", 100, 1000);
    expect(c.factor("user")).toBeLessThanOrEqual(2);
  });
});

describe("estimatePromptHeight", () => {
  const base: Prompt = {
    id: "p:1",
    agentId: "default",
    kind: "approval",
    state: "open",
    createdAt: "2026-12-08T10:00:00Z",
    messageId: "",
    title: "Hermes wants to delete a folder",
    detail: "rm -rf build",
    cautious: false,
    choices: ["once", "always", "deny"],
    answer: "",
  };

  it("is small once closed and grows with questions", () => {
    const open = estimatePromptHeight(base, 360);
    expect(open).toBeGreaterThan(100);
    expect(estimatePromptHeight({ ...base, state: "answered" }, 360)).toBeLessThan(40);
    const q = (n: number): Prompt => ({
      ...base,
      kind: "question",
      choices: undefined,
      questions: Array.from({ length: n }, (_, i) => ({ id: `q${i}`, text: "Which?", choices: ["a", "b", "c"], recommended: -1, multi: false })),
    });
    expect(estimatePromptHeight(q(2), 360)).toBeGreaterThan(estimatePromptHeight(q(1), 360) + 100);
  });
});

describe("estimateTaskHeight", () => {
  it("is the same while running and once ended", () => {
    const h = estimateTaskHeight(task());
    expect(h).toBeGreaterThan(50);
    expect(h).toBeLessThan(90);
    expect(estimateTaskHeight(task({ state: "done", summary: "A long summary ".repeat(20) }))).toBe(h);
  });
});

describe("estimateItem", () => {
  it("estimates each row kind as its own estimate does", () => {
    const msg = m("agent", "hello there");
    expect(estimateItem({ kind: "message", msg }, 375)).toBe(estimateHeight(msg, 375));
    const t = task();
    expect(estimateItem({ kind: "task", task: t }, 375)).toBe(estimateTaskHeight(t));
    const p: Prompt = {
      id: "p:1",
      agentId: "default",
      kind: "approval",
      state: "open",
      createdAt: "2026-12-08T10:00:00Z",
      messageId: "",
      title: "Hermes wants to run a command",
      detail: "ls",
      cautious: false,
      answer: "",
    };
    expect(estimateItem({ kind: "prompt", prompt: p }, 375)).toBe(estimatePromptHeight(p, 375));
  });

  it("estimates the typing row as an empty streaming agent bubble", () => {
    const empty: Message = { ...m("agent", ""), state: "streaming" };
    expect(estimateItem({ kind: "typing", agentId: "default" }, 375)).toBe(estimateHeight(empty, 375));
  });
});

describe("estimateReportHeight", () => {
  const report = (lines: number): Message => ({
    ...m("user", ["## Garden", ...Array.from({ length: lines }, (_, i) => `- bed ${i}: watered`)].join("\n")),
    id: `rep:${lines}`,
    kind: "scheduled_report",
    title: "Plant watering",
  });
  const notice: Message = { ...m("user", "Background task finished"), kind: "notice" };

  it("is taller than a notice, clamped while collapsed, and taller open", () => {
    const short = estimateReportHeight(report(9), 375, false);
    expect(short).toBeGreaterThan(NOTICE_HEIGHT);
    expect(estimateReportHeight(report(90), 375, false)).toBe(short);
    expect(estimateReportHeight(report(90), 375, true)).toBeGreaterThan(short);
  });

  it("is how estimateItem sizes kinded messages, open or not", () => {
    const r = report(90);
    expect(estimateItem({ kind: "message", msg: r }, 375)).toBe(estimateReportHeight(r, 375, false));
    openReports.add(r.id);
    try {
      expect(estimateItem({ kind: "message", msg: r }, 375)).toBe(estimateReportHeight(r, 375, true));
    } finally {
      openReports.delete(r.id);
    }
    expect(estimateItem({ kind: "message", msg: notice }, 375)).toBe(NOTICE_HEIGHT);
  });
});
