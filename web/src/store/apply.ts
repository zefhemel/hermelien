// The rules for applying what the server says to the client's copies, in one
// place: journal events, acks of sends and refused sends. Pure functions; the
// IndexedDB cache (db.ts) stores their results and the in-memory chat
// (chat.ts) shows them, so the two can't drift apart.

import type { Agent, Event, Message, Prompt, Task } from "../protocol";

/** The message an event leaves: the server's copy replaces any earlier one. */
export function applyEvent(prev: Message | undefined, e: Event): Message | undefined {
  return e.type === "message.upserted" ? e.data : prev;
}

export function applyPromptEvent(prev: Prompt | undefined, e: Event): Prompt | undefined {
  return e.type === "prompt.upserted" ? e.data : prev;
}

export function applyTaskEvent(prev: Task | undefined, e: Event): Task | undefined {
  return e.type === "task.upserted" ? e.data : prev;
}

/** The agent an event leaves. A status for an agent not known yet leaves none. */
export function applyAgentEvent(prev: Agent | undefined, e: Event): Agent | undefined {
  if (e.type === "agent.upserted") return e.data;
  if (e.type === "agent.status" && prev) return { ...prev, status: e.data.status };
  return prev;
}

/** What a batch of events writes, in order. */
export interface Applied {
  messages: Message[];
  /** Upserted agents (a status change alone doesn't touch the agent list). */
  agents: Agent[];
  /** Each agent's status after the batch. */
  statuses: Map<string, string>;
  prompts: Prompt[];
  tasks: Task[];
}

export function applied(events: Event[]): Applied {
  const out: Applied = { messages: [], agents: [], statuses: new Map(), prompts: [], tasks: [] };
  for (const e of events) {
    const m = applyEvent(undefined, e);
    if (m) out.messages.push(m);
    const p = applyPromptEvent(undefined, e);
    if (p) out.prompts.push(p);
    const t = applyTaskEvent(undefined, e);
    if (t) out.tasks.push(t);
    if (e.type === "agent.upserted") {
      out.agents.push(e.data);
      out.statuses.set(e.data.id, e.data.status);
    } else if (e.type === "agent.status") {
      out.statuses.set(e.agentId, e.data.status);
    }
  }
  return out;
}

/** An acked send: under the server's id, and complete unless the server already moved it on. */
export function applyAck(msg: Message, messageId: string): Message {
  return { ...msg, id: messageId, state: msg.state === "sending" ? "complete" : msg.state };
}

/** A send the server refused. */
export function failSend(msg: Message): Message {
  return { ...msg, state: "failed" };
}

/** The id of the optimistic copy a server message replaces, if any. */
export function optimisticId(m: Message): string | undefined {
  return m.clientId && m.clientId !== m.id ? m.clientId : undefined;
}

export function timeOf(createdAt: string): number {
  const t = Date.parse(createdAt);
  return Number.isFinite(t) ? t : 0;
}

/**
 * A time-ordered list with `m` in it: it replaces the message with its id and
 * the optimistic copy stored under its clientId. It goes after messages with
 * the same time (new messages almost always go at the end).
 */
export function replaceOptimistic(list: readonly Message[], m: Message): Message[] {
  const local = optimisticId(m);
  const out = list.filter((x) => x.id !== m.id && x.id !== local);
  const t = timeOf(m.createdAt);
  let i = out.length;
  while (i > 0 && timeOf(out[i - 1].createdAt) > t) i--;
  out.splice(i, 0, m);
  return out;
}
