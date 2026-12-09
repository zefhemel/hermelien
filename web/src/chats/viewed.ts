// The unread dot: this device's last view of each chat, kept in one meta row
// ("viewed"). A chat shows the dot when an agent message is newer than that.
// Chats this device never viewed count from when it first kept view times,
// so an old chat isn't unread just because it was never opened here.

import { signal } from "@preact/signals";
import { messages } from "../store/chat";
import { getMeta, setMeta, type Viewed } from "../store/db";
import { timeOf } from "../time";
import { cacheDB } from "./cache";

/** View times kept, newest first; older chats count from `since` again. */
const KEEP = 500;

/** Null until loaded from the cache. */
const viewed = signal<Viewed | null>(null);
/** Views marked before the times were loaded. */
const early: Record<string, number> = {};
let loading: Promise<void> | undefined;

/** Loads the view times once (and starts keeping them on first use). */
export function loadViewed(now = Date.now()): Promise<void> {
  loading ??= (async () => {
    const db = await cacheDB();
    const v = (db && (await getMeta(db, "viewed"))) || { since: now, at: {} };
    viewed.value = { since: v.since, at: { ...v.at, ...early } };
    await save();
  })();
  return loading;
}

async function save(): Promise<void> {
  const db = await cacheDB();
  const v = viewed.peek();
  if (!db || !v) return;
  const at = Object.fromEntries(Object.entries(v.at).sort((a, b) => b[1] - a[1]).slice(0, KEEP));
  await setMeta(db, "viewed", { since: v.since, at });
}

/** This device viewed the chat now (switching to it or away from it). */
export function markViewed(chat: string, t = Date.now()): void {
  const v = viewed.peek();
  if (!v) {
    early[chat] = t;
    void loadViewed();
    return;
  }
  viewed.value = { since: v.since, at: { ...v.at, [chat]: t } };
  void save();
}

/** When the chat's newest agent reply in memory was written; 0 for none. */
export function newestReplyAt(chat: string): number {
  const list = messages.value.get(chat) ?? [];
  for (let i = list.length - 1; i >= 0; i--) {
    const m = list[i];
    if (m.role === "agent" && m.kind !== "notice") return timeOf(m.createdAt);
  }
  return 0;
}

/**
 * Whether the chat has an agent message newer than this device's last view.
 * The messages in memory say when the last reply came; for a chat with none
 * there, `activeAt` (the list's last activity) stands in.
 */
export function isUnread(chat: string, activeAt = 0): boolean {
  const v = viewed.value;
  if (!v) return false;
  return (newestReplyAt(chat) || activeAt) > (v.at[chat] ?? v.since);
}

/** For tests. */
export function resetViewed(): void {
  viewed.value = null;
  loading = undefined;
  for (const k of Object.keys(early)) delete early[k];
}
