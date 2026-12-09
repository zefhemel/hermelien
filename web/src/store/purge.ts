// Trimming the IndexedDB cache (db.ts schedulePurge): its own chunk, as it
// only runs in idle time after launch.

import { isLiveTask } from "../model";
import { timeOf } from "../time";
import { chatRange, type DB } from "./db";

/** Whether a chat key (model.ts chatKey) is an agent's Bot Chat. */
const isBotChat = (chat: string) => !chat.includes("/");

/** The agent a chat key belongs to. */
const agentOf = (chat: string) => chat.split("/")[0];

/** How many chats besides the Bot Chat an agent keeps cached. */
export const CACHED_CHATS = 5;

/**
 * Trims the cache. Per agent it keeps the Bot Chat's newest `perAgent`
 * messages, and the newest `perChat` of its CACHED_CHATS most recently active
 * other chats (by newest message); the rest go whole (they reload from history). Messages
 * waiting in the outbox are never removed. Closed prompts and ended tasks
 * older than a chat's oldest remaining message go too (their place in the
 * chat is gone). Returns the number of messages removed.
 */
export async function purge(db: DB, perAgent = 2000, perChat = 200): Promise<number> {
  const tx = db.transaction(["messages", "outbox", "prompts", "tasks"], "readwrite");
  const pending = new Set(await tx.objectStore("outbox").getAllKeys());
  const index = tx.objectStore("messages").index("byChatTime");
  // Each chat with the time of its newest message: from the end of the
  // index, step back one chat at a time ([chat] sorts before its rows).
  const latest: { chat: string; ts: number }[] = [];
  for (let c = await index.openKeyCursor(null, "prev"); c; c = await c.continue([c.key[0]] as never)) {
    latest.push({ chat: c.key[0], ts: c.key[1] });
  }
  // Each agent's other chats, ranked newest first.
  latest.sort((a, b) => b.ts - a.ts);
  const others = new Map<string, number>();
  const keep = (chat: string) => {
    if (isBotChat(chat)) return perAgent;
    const agent = agentOf(chat);
    const rank = others.get(agent) ?? 0;
    others.set(agent, rank + 1);
    return rank < CACHED_CHATS ? perChat : 0;
  };
  let removed = 0;
  for (const { chat } of latest) {
    const max = keep(chat);
    if ((await index.count(chatRange(chat))) <= max) continue;
    let seen = 0;
    for (let cur = await index.openCursor(chatRange(chat), "prev"); cur; cur = await cur.continue()) {
      if (seen < max) seen++;
      else if (!(cur.value.clientId && pending.has(cur.value.clientId))) {
        await cur.delete();
        removed++;
      }
    }
    const oldest = (await index.openCursor(chatRange(chat)))?.value.ts ?? Infinity;
    const prompts = tx.objectStore("prompts").index("byChat");
    for (let pc = await prompts.openCursor(chat); pc; pc = await pc.continue()) {
      if (pc.value.state !== "open" && timeOf(pc.value.createdAt) < oldest) await pc.delete();
    }
    const tasks = tx.objectStore("tasks").index("byChat");
    for (let tc = await tasks.openCursor(chat); tc; tc = await tc.continue()) {
      if (!isLiveTask(tc.value) && timeOf(tc.value.startedAt) < oldest) await tc.delete();
    }
  }
  await tx.done;
  return removed;
}
