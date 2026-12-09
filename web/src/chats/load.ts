// A chat's cache, brought into memory on switching to it (switch.ts): its
// messages, prompts and tasks, merged with what memory holds (which stays:
// it is never older than the cache, which every frame reaches first).
// Cached rows older than the chat's floor (rows a switch dropped to leave no
// gap, switch.ts) stay out, unless memory has paged back past them since
// (its oldest row that is neither local nor streaming, which a drop keeps).

import type { Message } from "../protocol";
import { mergeMessages, messages, prompts, tasks, upsertPrompt, upsertTask } from "../store/chat";
import { timeOf } from "../time";
import { loadPrompts, loadRecent, loadTasks, type DB } from "../store/db";
import { CACHED_MESSAGES } from "../sync/connection";

/** Local rows: waiting in Hermes's queue, or a send not (yet) taken. Not in the transcript. */
export const isLocal = (m: Message) => m.state === "queued" || m.state === "steering" || m.state === "sending" || m.state === "failed";

/** The chat's floor, per chat key (ms). */
export const floors = new Map<string, number>();

export async function loadChat(db: DB, chat: string): Promise<void> {
  const [msgs, ps, ts] = await Promise.all([loadRecent(db, chat, CACHED_MESSAGES), loadPrompts(db, chat), loadTasks(db, chat)]);
  const oldest = (messages.peek().get(chat) ?? []).find((m) => !isLocal(m) && m.state !== "streaming");
  const floor = Math.min(floors.get(chat) ?? -Infinity, oldest ? timeOf(oldest.createdAt) : Infinity);
  mergeMessages(chat, msgs.filter((m) => timeOf(m.createdAt) >= floor));
  const have = new Set([...prompts(chat).peek(), ...tasks(chat).peek()].map((x) => x.id));
  for (const p of ps) if (!have.has(p.id)) upsertPrompt(p);
  for (const t of ts) if (!have.has(t.id)) upsertTask(t);
}
