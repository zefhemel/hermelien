// A chat's cache, brought into memory on switching to it (switch.ts): its
// messages, prompts and tasks, merged with what memory holds (which stays:
// it is never older than the cache, which every frame reaches first).

import { mergeMessages, prompts, tasks, upsertPrompt, upsertTask } from "../store/chat";
import { loadPrompts, loadRecent, loadTasks, type DB } from "../store/db";
import { CACHED_MESSAGES } from "../sync/connection";

export async function loadChat(db: DB, chat: string): Promise<void> {
  const [msgs, ps, ts] = await Promise.all([loadRecent(db, chat, CACHED_MESSAGES), loadPrompts(db, chat), loadTasks(db, chat)]);
  mergeMessages(chat, msgs);
  const have = new Set([...prompts(chat).peek(), ...tasks(chat).peek()].map((x) => x.id));
  for (const p of ps) if (!have.has(p.id)) upsertPrompt(p);
  for (const t of ts) if (!have.has(t.id)) upsertTask(t);
}
