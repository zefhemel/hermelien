// The chat timeline: messages with prompt and task cards placed among them. A
// prompt card goes just before the reply it belongs to, so it reads request,
// question, reply; a task card follows its message (the reply says the work
// started). Cards of one message keep their time order; a card without a
// message goes by time. Cards are rows like messages, so
// they scroll with the conversation and are measured the same way. Checklist
// turns (task kind "turn") are not cards: the reply's activity line covers
// them, and they show in Activity only. While a reply is awaited, a typing
// placeholder row ends the timeline.

import type { Message, Prompt, Task } from "../protocol";
import { timeOf } from "../time";

/** A message as a timeline row. */
export interface MessageRow {
  kind: "message";
  msg: Message;
}

/** The placeholder row after the user's message until the reply starts. */
export interface TypingRow {
  kind: "typing";
  agentId: string;
}

/** A prompt card as a timeline row. */
export interface PromptRow {
  kind: "prompt";
  prompt: Prompt;
}

/** A background task card as a timeline row. */
export interface TaskRow {
  kind: "task";
  task: Task;
}

export type Item = MessageRow | TypingRow | PromptRow | TaskRow;

// One row object per message object: rows are immutable like messages, so
// per-row caches (MessageList's estimates) stay valid across rebuilds.
const messageRows = new WeakMap<Message, MessageRow>();

function messageRow(msg: Message): MessageRow {
  let row = messageRows.get(msg);
  if (!row) messageRows.set(msg, (row = { kind: "message", msg }));
  return row;
}

/**
 * The row's identity in the list (measured heights, the height cache, data-id).
 * A prompt card's includes its state: a card that closes is a new row (new
 * height). A task card keeps its id: it keeps one height while it runs and
 * once ended.
 */
export function rowKey(i: Item): string {
  switch (i.kind) {
    case "message":
      return i.msg.id;
    case "typing":
      return `typing:${i.agentId}`;
    case "prompt":
      return `${i.prompt.id}#${i.prompt.state}`;
    case "task":
      return i.task.id;
  }
}

/**
 * The row's content grows at its end: a reply streaming in, or the typing
 * placeholder (which becomes one). Scrolled up into it, its top stays put.
 */
export function growsAtEnd(i: Item): boolean {
  return i.kind === "typing" || (i.kind === "message" && i.msg.state === "streaming");
}

/**
 * The row's content is final, so a measured height stays its height: not
 * growing, and not a message still sending (the server's copy replaces it).
 */
export function settled(i: Item): boolean {
  return !growsAtEnd(i) && !(i.kind === "message" && i.msg.state === "sending");
}

/**
 * Which height calibration a row shares (estimate.ts Calibration): messages
 * by role (the typing placeholder is an agent bubble), prompt cards together,
 * and task cards on their own, since their estimate is exact and must not be
 * skewed by (or skew) the prompts'.
 */
export function calibrationKey(i: Item): string {
  switch (i.kind) {
    case "message":
      return i.msg.role;
    case "typing":
      return "agent";
    case "prompt":
      return "card";
    case "task":
      return "task";
  }
}

/** Waiting (up next) or cancelled: not a row in the chat. */
export const isHidden = (m: Message) => m.state === "queued" || m.state === "steering" || m.state === "cancelled";

/** The newest message the chat shows (waiting and cancelled ones are not in it). */
export function lastShown(list: readonly Message[]): Message | undefined {
  for (let i = list.length - 1; i >= 0; i--) if (!isHidden(list[i])) return list[i];
  return undefined;
}

const live = (t: Task) => t.state === "running" || t.state === "needs_you";

/**
 * Merges an agent's messages (oldest first), prompts and tasks. A closed
 * prompt or ended task that would sit before the first loaded message is left
 * out: its place in the chat is in history not loaded yet. With `typingFor`
 * (the agent id), the typing placeholder ends the timeline.
 */
export function buildTimeline(all: Message[], prompts: Prompt[], tasks: Task[] = [], typingFor?: string): Item[] {
  // Waiting messages live in the up next tray; a cancelled one is gone.
  const msgs = all.some(isHidden) ? all.filter((m) => !isHidden(m)) : all;
  const shown = tasks.filter((t) => t.kind !== "turn");
  const out: Item[] =
    prompts.length === 0 && shown.length === 0 ? msgs.map(messageRow) : withCards(msgs, prompts, shown);
  if (typingFor !== undefined) out.push({ kind: "typing", agentId: typingFor });
  return out;
}

function withCards(msgs: Message[], prompts: Prompt[], shown: Task[]): Item[] {
  const index = new Map(msgs.map((m, i) => [m.id, i]));
  const card = (at: string, open: boolean, messageId: string, row: PromptRow | TaskRow) => ({
    at: timeOf(at),
    open,
    messageId,
    row,
  });
  const cards = [
    ...prompts.map((p) => card(p.createdAt, p.state === "open", p.messageId, { kind: "prompt", prompt: p })),
    ...shown.map((t) => card(t.startedAt, live(t), t.messageId, { kind: "task", task: t })),
  ].sort((a, b) => a.at - b.at);
  // Cards to put after message i; -1 for before the first message.
  const after = new Map<number, (PromptRow | TaskRow)[]>();
  for (const c of cards) {
    let at = c.messageId ? index.get(c.messageId) : undefined;
    // A prompt goes before its reply, which is after the message before it.
    if (at !== undefined && c.row.kind === "prompt") at--;
    if (at === undefined) {
      let i = msgs.length - 1;
      while (i >= 0 && timeOf(msgs[i].createdAt) > c.at) i--;
      if (i < 0 && !c.open && msgs.length > 0) continue;
      at = i;
    }
    const list = after.get(at);
    if (list) list.push(c.row);
    else after.set(at, [c.row]);
  }
  const out: Item[] = [...(after.get(-1) ?? [])];
  msgs.forEach((m, i) => {
    out.push(messageRow(m));
    for (const r of after.get(i) ?? []) out.push(r);
  });
  return out;
}
