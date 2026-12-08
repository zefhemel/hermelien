// The chat timeline: messages with prompt and task cards placed among them. A
// prompt card goes just before the reply it belongs to, so it reads request,
// question, reply; a task card follows its message (the reply says the work
// started). Cards of one message keep their time order; a card without a
// message goes by time. Cards are rows like messages, so
// they scroll with the conversation and are measured the same way. Checklist
// turns (task kind "turn") are not cards: the reply's activity line covers
// them, and they show in Activity only.

import type { Message, Prompt, Task } from "../protocol";

/** A prompt card as a timeline row. Shaped like a message where the list looks. */
export interface PromptRow {
  kind: "prompt";
  /** The prompt id plus its state: a card that closes is a new row (new height). */
  id: string;
  role: "card";
  state: "complete";
  createdAt: string;
  clientId?: undefined;
  prompt: Prompt;
}

/** A background task card as a timeline row. */
export interface TaskRow {
  kind: "task";
  /** The task id (its card keeps one height while it runs and once ended). */
  id: string;
  role: "card";
  state: "complete";
  createdAt: string;
  clientId?: undefined;
  task: Task;
}

export type Item = Message | PromptRow | TaskRow;

export function isPromptRow(i: Item): i is PromptRow {
  return (i as PromptRow).kind === "prompt";
}

export function isTaskRow(i: Item): i is TaskRow {
  return (i as TaskRow).kind === "task";
}

/** A card row of either kind. */
export function isCardRow(i: Item): i is PromptRow | TaskRow {
  return isPromptRow(i) || isTaskRow(i);
}

function promptRow(p: Prompt): PromptRow {
  return { kind: "prompt", id: `${p.id}#${p.state}`, role: "card", state: "complete", createdAt: p.createdAt, prompt: p };
}

function taskRow(t: Task): TaskRow {
  return { kind: "task", id: t.id, role: "card", state: "complete", createdAt: t.startedAt, task: t };
}

/**
 * Which height calibration a row shares (estimate.ts Calibration): messages
 * by role, prompt cards together, and task cards on their own, since their
 * estimate is exact and must not be skewed by (or skew) the prompts'.
 */
export function calibrationKey(i: Item): string {
  return isTaskRow(i) ? "task" : i.role;
}

const ms = (t: string) => {
  const v = Date.parse(t);
  return Number.isFinite(v) ? v : 0;
};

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
 * out: its place in the chat is in history not loaded yet.
 */
export function buildTimeline(all: Message[], prompts: Prompt[], tasks: Task[] = []): Item[] {
  // Waiting messages live in the up next tray; a cancelled one is gone.
  const msgs = all.some(isHidden) ? all.filter((m) => !isHidden(m)) : all;
  const shown = tasks.filter((t) => t.kind !== "turn");
  if (prompts.length === 0 && shown.length === 0) return msgs;
  const index = new Map(msgs.map((m, i) => [m.id, i]));
  const cards: { at: number; open: boolean; messageId: string; row: PromptRow | TaskRow }[] = [
    ...prompts.map((p) => ({ at: ms(p.createdAt), open: p.state === "open", messageId: p.messageId, row: promptRow(p) })),
    ...shown.map((t) => ({ at: ms(t.startedAt), open: live(t), messageId: t.messageId, row: taskRow(t) })),
  ].sort((a, b) => a.at - b.at);
  // Cards to put after message i; -1 for before the first message.
  const after = new Map<number, (PromptRow | TaskRow)[]>();
  for (const c of cards) {
    let at = c.messageId ? index.get(c.messageId) : undefined;
    // A prompt goes before its reply, which is after the message before it.
    if (at !== undefined && c.row.kind === "prompt") at--;
    if (at === undefined) {
      let i = msgs.length - 1;
      while (i >= 0 && ms(msgs[i].createdAt) > c.at) i--;
      if (i < 0 && !c.open && msgs.length > 0) continue;
      at = i;
    }
    const list = after.get(at);
    if (list) list.push(c.row);
    else after.set(at, [c.row]);
  }
  const out: Item[] = [...(after.get(-1) ?? [])];
  msgs.forEach((m, i) => {
    out.push(m);
    for (const r of after.get(i) ?? []) out.push(r);
  });
  return out;
}
