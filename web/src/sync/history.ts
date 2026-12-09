// History paging: older messages than the oldest loaded, a page at a time,
// prepended to the chat's list (by chat key). Each chat pages on its own: until a page
// comes back with nothing new (`hasMore`), one request at a time, and after a
// failure not again for RETRY_MS.

import { apiFetch } from "../api";
import { is, type Message } from "../protocol";
import { mergeMessages, messages } from "../store/chat";

/** Messages per page. */
export const PAGE = 50;
/** After a failed page, wait this long before trying again. */
export const RETRY_MS = 5000;

/** A page of a chat's history (by chat key) before a message id ("": the newest page). */
export type FetchHistory = (chat: string, before: string, limit: number) => Promise<Message[]>;

/** GET /api/history?agentId=&sessionId=&before=&limit= → Message[], oldest first. */
export const fetchHistory: FetchHistory = async (chat, before, limit) => {
  const [agentId, sessionId] = chat.split("/");
  const q = new URLSearchParams({ agentId });
  if (sessionId) q.set("sessionId", sessionId);
  q.set("before", before);
  q.set("limit", String(limit));
  const body = await apiFetch<unknown>(`/api/history?${q}`, {
    headers: { Accept: "application/json" },
    fallback: "history",
  });
  return Array.isArray(body) ? body.filter((m) => is("Message", m)) : [];
};

interface Paging {
  hasMore: boolean;
  loading: boolean;
  retryAt: number;
}

const paging = new Map<string, Paging>();

function pagingOf(chat: string): Paging {
  let p = paging.get(chat);
  if (!p) paging.set(chat, (p = { hasMore: true, loading: false, retryAt: 0 }));
  return p;
}

/** Whether the chat may have older history than what is loaded. */
export function hasMore(chat: string): boolean {
  return pagingOf(chat).hasMore;
}

/**
 * Whether loadOlder would fetch now: more may exist, no page is in flight,
 * no failure is waiting out RETRY_MS, and there is a message to page back from
 * (until then sync fills the list).
 */
export function canLoadOlder(chat: string): boolean {
  const p = pagingOf(chat);
  return !p.loading && p.hasMore && Date.now() >= p.retryAt && (messages.value.get(chat)?.length ?? 0) > 0;
}

/**
 * Loads the page before the oldest loaded message and prepends it. Resolves
 * with how many messages were added (0 when canLoadOlder is false); a page
 * adding none ends paging. A failure resolves 0 and waits RETRY_MS.
 */
export async function loadOlder(chat: string, fetchPage: FetchHistory = fetchHistory): Promise<number> {
  if (!canLoadOlder(chat)) return 0;
  const p = pagingOf(chat);
  const oldest = messages.value.get(chat)![0].id;
  p.loading = true;
  let older: Message[];
  try {
    older = await fetchPage(chat, oldest, PAGE);
  } catch {
    p.loading = false;
    p.retryAt = Date.now() + RETRY_MS;
    return 0;
  }
  p.loading = false;
  const before = messages.value.get(chat)?.length ?? 0;
  mergeMessages(chat, older);
  const added = (messages.value.get(chat)?.length ?? 0) - before;
  if (older.length === 0 || added === 0) p.hasMore = false;
  return added;
}

/** Forgets a chat's paging state: it may page back again (chats/switch.ts, after a drop). */
export function resetPaging(chat: string): void {
  paging.delete(chat);
}

/** Forgets all paging state (tests, or a fresh cache). */
export function resetHistory(): void {
  paging.clear();
}
