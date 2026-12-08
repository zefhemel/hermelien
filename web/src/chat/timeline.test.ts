import { describe, expect, it } from "vitest";
import type { Message, Prompt } from "../protocol";
import { task } from "./testTask";
import { buildTimeline, calibrationKey, isPromptRow, isTaskRow, lastShown } from "./timeline";

const msg = (id: string, sec: number, role: "user" | "agent" = "agent"): Message => ({
  id,
  agentId: "default",
  role,
  text: id,
  state: "complete",
  createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString(),
});
const prompt = (id: string, sec: number, over: Partial<Prompt> = {}): Prompt => ({
  id,
  agentId: "default",
  kind: "approval",
  state: "open",
  createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString(),
  messageId: "",
  title: id,
  detail: "",
  cautious: false,
  answer: "",
  ...over,
});
const ids = (items: ReturnType<typeof buildTimeline>) =>
  items.map((i) => (isPromptRow(i) ? i.prompt.id : isTaskRow(i) ? i.task.id : i.id));

describe("buildTimeline", () => {
  it("puts a prompt card before its reply, else by time", () => {
    const msgs = [msg("u1", 1, "user"), msg("a1", 2), msg("u2", 10, "user"), msg("a2", 11)];
    const items = buildTimeline(msgs, [
      prompt("p:late", 5, { messageId: "a1" }),
      prompt("p:first", 3, { messageId: "a1" }),
      prompt("p:loose", 12),
    ]);
    expect(ids(items)).toEqual(["u1", "p:first", "p:late", "a1", "u2", "a2", "p:loose"]);
  });

  it("leaves out closed cards older than the loaded messages, keeps open ones", () => {
    const msgs = [msg("a5", 50)];
    const items = buildTimeline(msgs, [prompt("p:old", 1, { state: "answered" }), prompt("p:open", 2)]);
    expect(ids(items)).toEqual(["p:open", "a5"]);
  });

  it("gives a closed card a new row id", () => {
    const [open] = buildTimeline([], [prompt("p:1", 1)]);
    const [closed] = buildTimeline([], [prompt("p:1", 1, { state: "expired" })]);
    expect(open.id).not.toBe(closed.id);
  });

  it("returns the message list itself when there are no cards", () => {
    const msgs = [msg("a1", 1)];
    expect(buildTimeline(msgs, [])).toBe(msgs);
  });

  it("puts a task card after its message, and leaves out checklist turns", () => {
    const msgs = [msg("u1", 1, "user"), msg("a1", 2), msg("a2", 20)];
    const at = (sec: number) => new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString();
    const items = buildTimeline(
      msgs,
      [prompt("p:1", 3, { messageId: "a1" })],
      [
        task({ id: "t:sub", messageId: "a1", startedAt: at(4) }),
        task({ id: "t:proc", kind: "process", messageId: "", startedAt: at(25) }),
        task({ id: "t:turn:x", kind: "turn", messageId: "a1", startedAt: at(5) }),
      ],
    );
    expect(ids(items)).toEqual(["u1", "p:1", "a1", "t:sub", "a2", "t:proc"]);
  });
});

describe("buildTimeline waiting messages", () => {
  const user = (id: string, sec: number, state: Message["state"]): Message => ({ ...msg(id, sec, "user"), state });
  it("leaves out queued, steering and cancelled messages", () => {
    const msgs = [
      msg("a0", 0),
      user("q1", 1, "queued"),
      user("s1", 2, "steering"),
      user("c1", 3, "cancelled"),
      user("u1", 4, "complete"),
    ];
    expect(ids(buildTimeline(msgs, [], []))).toEqual(["a0", "u1"]);
    expect(ids(buildTimeline(msgs, [prompt("p:1", 5)], [task({ id: "t:1", startedAt: at0(6) })]))).toEqual([
      "a0",
      "u1",
      "p:1",
      "t:1",
    ]);
  });
});

const at0 = (sec: number) => new Date(Date.UTC(2026, 11, 8, 10, 0, sec)).toISOString();

describe("calibrationKey", () => {
  it("keeps task cards apart from prompt cards", () => {
    const p: Prompt = {
      id: "p:1",
      agentId: "default",
      kind: "approval",
      state: "open",
      createdAt: msg("a", 1).createdAt,
      messageId: "a",
      title: "Hermes wants to run a command",
      detail: "",
      cautious: false,
      choices: ["once", "deny"],
      answer: "",
    };
    const rows = buildTimeline([msg("a", 0), msg("u", 2, "user")], [p], [task({ messageId: "a" })]);
    expect(rows.map(calibrationKey)).toEqual(["card", "agent", "task", "user"]);
  });
});

describe("lastShown", () => {
  it("skips waiting and cancelled messages, so a busy send adds no second typing row", () => {
    const q = (id: string, sec: number, state: Message["state"]): Message => ({ ...msg(id, sec, "user"), state });
    const list = [msg("ask", 1, "user"), q("one", 2, "queued"), q("two", 3, "steering"), q("gone", 4, "cancelled")];
    expect(lastShown(list)?.id).toBe("ask");
    expect(lastShown([q("one", 2, "queued")])).toBeUndefined();
    expect(lastShown([...list, msg("reply", 5)])?.id).toBe("reply");
  });
});
