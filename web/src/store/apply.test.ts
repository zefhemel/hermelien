import { describe, expect, it } from "vitest";
import type { Agent, Event, Message, Prompt, Task, WireMessage } from "../protocol";
import {
  applied,
  applyAck,
  applyAgentEvent,
  applyEvent,
  applyPromptEvent,
  applyTaskEvent,
  failSend,
  replaceOptimistic,
} from "./apply";

const at = (sec: number) => new Date(Date.parse("2026-12-01T00:00:00Z") + sec * 1000).toISOString();

function msg(id: string, sec: number, extra: Partial<Message> = {}): Message {
  return { id, agentId: "default", role: "user", text: id, state: "complete", createdAt: at(sec), ...extra };
}

const agent = (id: string, status = ""): Agent => ({ id, name: id, title: "", avatar: "", status, unread: 0 });
const prompt = (id: string): Prompt => ({
  id,
  agentId: "default",
  kind: "approval",
  state: "open",
  createdAt: at(0),
  messageId: "",
  title: "",
  detail: "",
  cautious: false,
  answer: "",
});
const task = (id: string): Task => ({
  id,
  agentId: "default",
  kind: "process",
  state: "running",
  title: "",
  summary: "",
  startedAt: at(0),
  canSteer: false,
  canStop: false,
  messageId: "",
});

const upserted = (m: WireMessage): Event => ({ seq: 1, agentId: m.agentId, type: "message.upserted", data: m });
const agentUpserted = (a: Agent): Event => ({ seq: 1, agentId: a.id, type: "agent.upserted", data: a });
const statusOf = (agentId: string, s: string): Event => ({ seq: 1, agentId, type: "agent.status", data: { status: s } });
const promptUpserted = (p: Prompt): Event => ({ seq: 1, agentId: p.agentId, type: "prompt.upserted", data: p });
const taskUpserted = (t: Task): Event => ({ seq: 1, agentId: t.agentId, type: "task.upserted", data: t });

describe("applyEvent", () => {
  it("the server's copy replaces the earlier one", () => {
    const server = msg("s1", 1, { text: "edited" }) as WireMessage;
    expect(applyEvent(msg("s1", 1), upserted(server))).toEqual(server);
    expect(applyEvent(undefined, upserted(server))).toEqual(server);
  });

  it("other events leave a message as it was", () => {
    const m = msg("s1", 1);
    expect(applyEvent(m, statusOf("default", "Thinking…"))).toBe(m);
    expect(applyEvent(undefined, agentUpserted(agent("default")))).toBeUndefined();
  });

  it("prompts, tasks and agents take their own events", () => {
    const p = prompt("p1");
    const t = task("t1");
    expect(applyPromptEvent(undefined, promptUpserted(p))).toEqual(p);
    expect(applyPromptEvent(p, taskUpserted(t))).toBe(p);
    expect(applyTaskEvent(undefined, taskUpserted(t))).toEqual(t);
    expect(applyTaskEvent(t, promptUpserted(p))).toBe(t);
    expect(applyAgentEvent(undefined, agentUpserted(agent("a")))).toEqual(agent("a"));
    expect(applyAgentEvent(agent("a"), statusOf("a", "Typing…"))).toEqual(agent("a", "Typing…"));
    // A status for an agent not known yet leaves nothing to store.
    expect(applyAgentEvent(undefined, statusOf("a", "Typing…"))).toBeUndefined();
  });
});

describe("applied", () => {
  it("lists what a batch writes, in order, with each agent's last status", () => {
    const m1 = msg("s1", 1) as WireMessage;
    const m2 = msg("s1", 1, { text: "again" }) as WireMessage;
    const out = applied([
      statusOf("b", "Thinking…"),
      upserted(m1),
      agentUpserted(agent("a", "Typing…")),
      statusOf("a", ""),
      promptUpserted(prompt("p1")),
      upserted(m2),
      taskUpserted(task("t1")),
      agentUpserted(agent("b", "")),
    ]);
    expect(out.messages).toEqual([m1, m2]);
    expect(out.agents).toEqual([agent("a", "Typing…"), agent("b", "")]);
    expect([...out.statuses]).toEqual([
      ["b", ""],
      ["a", ""],
    ]);
    expect(out.prompts).toEqual([prompt("p1")]);
    expect(out.tasks).toEqual([task("t1")]);
  });
});

describe("applyAck", () => {
  it("moves an optimistic message to the server's id and completes it", () => {
    const m = msg("c1", 1, { clientId: "c1", state: "sending" });
    expect(applyAck(m, "s1")).toEqual({ ...m, id: "s1", state: "complete" });
  });

  it("keeps a state the server already gave it", () => {
    const m = msg("c1", 1, { clientId: "c1", state: "queued" });
    expect(applyAck(m, "s1")).toEqual({ ...m, id: "s1", state: "queued" });
  });
});

describe("failSend", () => {
  it("marks a send failed and keeps the rest", () => {
    const m = msg("s1", 1, { clientId: "c1", state: "sending" });
    expect(failSend(m)).toEqual({ ...m, state: "failed" });
  });
});

describe("replaceOptimistic", () => {
  it("inserts in time order, after messages with the same time", () => {
    const list = [msg("a", 1), msg("c", 3)];
    expect(replaceOptimistic(list, msg("b", 2)).map((m) => m.id)).toEqual(["a", "b", "c"]);
    expect(replaceOptimistic(list, msg("d", 3)).map((m) => m.id)).toEqual(["a", "c", "d"]);
    expect(list.map((m) => m.id)).toEqual(["a", "c"]); // not mutated
  });

  it("replaces a message with the same id", () => {
    const list = [msg("a", 1), msg("b", 2)];
    expect(replaceOptimistic(list, msg("a", 1, { text: "edited" }))).toEqual([msg("a", 1, { text: "edited" }), msg("b", 2)]);
  });

  it("the server copy replaces the optimistic one stored under its clientId", () => {
    const optimistic = msg("c1", 2, { clientId: "c1", state: "sending" });
    const server = msg("s1", 2, { clientId: "c1" });
    const out = replaceOptimistic([msg("a", 1), optimistic, msg("z", 5)], server);
    expect(out).toEqual([msg("a", 1), server, msg("z", 5)]);
  });

  it("drops a stale optimistic copy when the server copy is there too", () => {
    const optimistic = msg("c1", 2, { clientId: "c1", state: "sending" });
    const server = msg("s1", 2, { clientId: "c1", state: "streaming" });
    const out = replaceOptimistic([optimistic, server], { ...server, state: "complete" });
    expect(out).toEqual([{ ...server, state: "complete" }]);
  });
});
