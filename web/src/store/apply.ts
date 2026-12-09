// The rules for applying what the server says to the client's copies, in one
// place: journal events, acks of sends and refused sends. Pure functions; the
// IndexedDB cache (db.ts) stores their results and the in-memory chat
// (chat.ts) shows them, so the two can't drift apart.

import { chatKey } from "../model";
import type { Agent, Event, Message, Prompt, Task } from "../protocol";
import { timeOf } from "../time";

/** The message an event upserts (the server's copy replaces any earlier one), if any. */
export function messageOf(e: Event): Message | undefined {
  return e.type === "message.upserted" ? e.data : undefined;
}

/** The prompt an event upserts, if any. */
export function promptOf(e: Event): Prompt | undefined {
  return e.type === "prompt.upserted" ? e.data : undefined;
}

/** The task an event upserts, if any. */
export function taskOf(e: Event): Task | undefined {
  return e.type === "task.upserted" ? e.data : undefined;
}

/**
 * The agent an event leaves. A status for an agent not known yet leaves none;
 * the agent's own status is its Bot Chat's.
 */
export function applyAgentEvent(prev: Agent | undefined, e: Event): Agent | undefined {
  if (e.type === "agent.upserted") return e.data;
  if (e.type === "agent.status" && prev && !e.data.sessionId) return { ...prev, status: e.data.status };
  return prev;
}

/** What a batch of events writes, in order. */
export interface Applied {
  messages: Message[];
  /** Upserted agents (a status change alone doesn't touch the agent list). */
  agents: Agent[];
  /** Each chat's status after the batch, by chat key. */
  statuses: Map<string, string>;
  prompts: Prompt[];
  tasks: Task[];
}

export function applied(events: Event[]): Applied {
  const out: Applied = { messages: [], agents: [], statuses: new Map(), prompts: [], tasks: [] };
  for (const e of events) {
    const m = messageOf(e);
    if (m) out.messages.push(m);
    const p = promptOf(e);
    if (p) out.prompts.push(p);
    const t = taskOf(e);
    if (t) out.tasks.push(t);
    if (e.type === "agent.upserted") {
      out.agents.push(e.data);
      out.statuses.set(e.data.id, e.data.status);
    } else if (e.type === "agent.status") {
      out.statuses.set(chatKey(e.agentId, e.data.sessionId), e.data.status);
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
