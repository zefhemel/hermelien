// The chat timeline: messages with prompt cards placed among them. A card
// follows the message it belongs to (after any earlier cards of that
// message); a card without one goes by time. Cards are rows like messages, so
// they scroll with the conversation and are measured the same way.

import type { Message, Prompt } from "../protocol";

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

export type Item = Message | PromptRow;

export function isPromptRow(i: Item): i is PromptRow {
  return (i as PromptRow).kind === "prompt";
}

function promptRow(p: Prompt): PromptRow {
  return { kind: "prompt", id: `${p.id}#${p.state}`, role: "card", state: "complete", createdAt: p.createdAt, prompt: p };
}

const ms = (t: string) => {
  const v = Date.parse(t);
  return Number.isFinite(v) ? v : 0;
};

/**
 * Merges an agent's messages (oldest first) and prompts. A closed prompt that
 * would sit before the first loaded message is left out: its place in the
 * chat is in history not loaded yet.
 */
export function buildTimeline(msgs: Message[], prompts: Prompt[]): Item[] {
  if (prompts.length === 0) return msgs;
  const index = new Map(msgs.map((m, i) => [m.id, i]));
  // Cards to put after message i; -1 for before the first message.
  const after = new Map<number, Prompt[]>();
  const sorted = [...prompts].sort((a, b) => ms(a.createdAt) - ms(b.createdAt));
  for (const p of sorted) {
    let at = p.messageId ? index.get(p.messageId) : undefined;
    if (at === undefined) {
      const t = ms(p.createdAt);
      let i = msgs.length - 1;
      while (i >= 0 && ms(msgs[i].createdAt) > t) i--;
      if (i < 0 && p.state !== "open" && msgs.length > 0) continue;
      at = i;
    }
    const list = after.get(at);
    if (list) list.push(p);
    else after.set(at, [p]);
  }
  const out: Item[] = [];
  for (const p of after.get(-1) ?? []) out.push(promptRow(p));
  msgs.forEach((m, i) => {
    out.push(m);
    for (const p of after.get(i) ?? []) out.push(promptRow(p));
  });
  return out;
}
