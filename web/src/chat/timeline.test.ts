import { describe, expect, it } from "vitest";
import type { Message, Prompt } from "../protocol";
import { task } from "./testTask";
import { buildTimeline, calibrationKey, growsAtEnd, lastShown, rowKey, settled, type Item } from "./timeline";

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
  items.map((i) =>
    i.kind === "prompt" ? i.prompt.id : i.kind === "task" ? i.task.id : i.kind === "typing" ? "typing" : i.msg.id,
  );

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
    expect(rowKey(open)).not.toBe(rowKey(closed));
  });

  it("keeps one row object per message across rebuilds", () => {
    const msgs = [msg("a1", 1), msg("a2", 2)];
    const first = buildTimeline(msgs, []);
    expect(first.map((i) => i.kind === "message" && i.msg)).toEqual(msgs);
    const again = buildTimeline([...msgs, msg("a3", 3)], [prompt("p:1", 4)]);
    expect(again[0]).toBe(first[0]);
    expect(again[1]).toBe(first[1]);
  });

  it("ends with the typing row when a reply is awaited", () => {
    const msgs = [msg("u1", 1, "user")];
    expect(ids(buildTimeline(msgs, [prompt("p:1", 2)], [], "default"))).toEqual(["u1", "p:1", "typing"]);
    expect(ids(buildTimeline(msgs, [], [], "default"))).toEqual(["u1", "typing"]);
    expect(ids(buildTimeline(msgs, []))).toEqual(["u1"]);
    expect(ids(buildTimeline([], [], [], "default"))).toEqual(["typing"]);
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

  it("calibrates reports and notices on their own", () => {
    const row = (kind: "scheduled_report" | "notice"): Item => ({ kind: "message", msg: { ...msg("r", 1, "user"), kind } });
    expect(calibrationKey(row("scheduled_report"))).toBe("report");
    expect(calibrationKey(row("notice"))).toBe("notice");
  });

  it("calibrates the typing row with agent bubbles", () => {
    expect(calibrationKey({ kind: "typing", agentId: "default" })).toBe("agent");
  });
});

describe("row helpers", () => {
  const typing: Item = { kind: "typing", agentId: "default" };
  const row = (m: Message): Item => ({ kind: "message", msg: m });
  const state = (s: Message["state"]) => row({ ...msg("m1", 1), state: s });
  const card: Item = { kind: "prompt", prompt: prompt("p:1", 1) };
  const work: Item = { kind: "task", task: task({ id: "t:1" }) };

  it("rowKey: the message id, the agent's typing key, a prompt with its state, the task id", () => {
    expect(rowKey(state("complete"))).toBe("m1");
    expect(rowKey(typing)).toBe("typing:default");
    expect(rowKey(card)).toBe("p:1#open");
    expect(rowKey({ kind: "prompt", prompt: prompt("p:1", 1, { state: "answered" }) })).toBe("p:1#answered");
    expect(rowKey(work)).toBe("t:1");
  });

  it("growsAtEnd: a streaming reply and the typing row", () => {
    expect(growsAtEnd(state("streaming"))).toBe(true);
    expect(growsAtEnd(typing)).toBe(true);
    expect(growsAtEnd(state("complete"))).toBe(false);
    expect(growsAtEnd(state("sending"))).toBe(false);
    expect(growsAtEnd(card)).toBe(false);
    expect(growsAtEnd(work)).toBe(false);
  });

  it("settled: neither growing nor still sending", () => {
    expect(settled(state("complete"))).toBe(true);
    expect(settled(state("failed"))).toBe(true);
    expect(settled(card)).toBe(true);
    expect(settled(work)).toBe(true);
    expect(settled(state("streaming"))).toBe(false);
    expect(settled(state("sending"))).toBe(false);
    expect(settled(typing)).toBe(false);
  });
});

describe("silent replies", () => {
  const silent = (id: string, sec: number): Message => ({ ...msg(id, sec), text: "", state: "silent" });
  it("leaves a silent agent message out of the timeline", () => {
    expect(ids(buildTimeline([msg("ask", 1, "user"), silent("quiet", 2), msg("u2", 3, "user")], [], []))).toEqual([
      "ask",
      "u2",
    ]);
  });
  it("is skipped by lastShown", () => {
    expect(lastShown([msg("ask", 1, "user"), silent("quiet", 2)])?.id).toBe("ask");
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
