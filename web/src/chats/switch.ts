// Switching chats (spec "Switching"): the chat shown for an agent
// (visibleChat), and the agent itself when it's another one, which is
// remembered as lastAgent. sync/connection.ts tells the server (a view
// frame) whenever the chat shown changes.
//
// The draft is per chat (chat/drafts.ts): the chat left keeps its draft, and
// the chat shown starts from its own, loaded first. Then the chat's cached
// messages, prompts and tasks come from IndexedDB, and for a chat other than
// the Bot Chat its newest history page; live events take over from there.
// Everything is merged by id, so whatever came first stays (load.ts). When
// more than a page happened while the chat was closed, it pages back until
// the pages reach the cache (GAP_PAGES at most); if they don't, the cached
// rows older than what it fetched leave memory (local and streaming rows
// stay), and stay out on later switches (load.ts), so no silent gap is left
// (scrolling up pages back from there).
//
// A chat the server closes (chatClosed) while it's shown goes home, with a
// toast; so does a chat archived here.
//
// A New chat (newChat.tsx) is shown in place of an agent's chats: its
// visible chat is the Bot Chat meanwhile (nothing else exists yet), and
// newChatFor names the agent. Any switch leaves it.

import { effect, signal } from "@preact/signals";
import { needsLogin } from "../api";
import { drafts } from "../chat/drafts";
import { chatKey } from "../model";
import type { ChatClosedReason } from "../protocol";
import type { Message } from "../protocol";
import { chatsFrame, currentAgent, mergeMessages, messages, visibleChat } from "../store/chat";
import { timeOf } from "../time";
import { cache } from "../store/db";
import { readMeta, writeMeta } from "./cache";
import { homeOf, knownHome } from "./info";
import { floors, isLocal, loadChat } from "./load";
import { toast } from "./toast";
import { markViewed } from "./viewed";

/** The agent whose New chat is shown, if any. */
export const newChatFor = signal<string | null>(null);

/** Shows an empty New chat with the agent: nothing is created until its first message (newChat.tsx). */
export function startNewChat(agentId: string): void {
  show(agentId, "", true);
}

/** A New chat with the agent on screen (the shortcut, chat/lazyChats.ts): not on the login form, nor under a sheet. */
export function newChat(): void {
  if (!needsLogin.peek() && !document.querySelector(".sheet-backdrop")) startNewChat(currentAgent.peek());
}

/** Shows the chat: sessionId "" is the agent's Bot Chat. */
export function switchChat(agentId: string, sessionId: string): void {
  const chat = chatKey(agentId, sessionId);
  if (drafts.has(chat)) {
    show(agentId, sessionId);
    return;
  }
  // The meta key is main.tsx's draftKey: the Bot Chat's is `draft:<agentId>`.
  void readMeta(`draft:${chat}`).then((d) => {
    if (!drafts.has(chat)) drafts.set(chat, d ?? "");
    show(agentId, sessionId);
  });
}

/**
 * Opens the chat an @session chip (chat/chipClicks.ts) or a link
 * (push/link.ts) names: the agent's Bot Chat when it's named by its own
 * session id. Not knowing that id yet, it switches at once and goes home if
 * the id turns out to be the Bot Chat's.
 */
export function openRef(agentId: string, sessionId: string): void {
  const home = knownHome(agentId);
  switchChat(agentId, sessionId === home ? "" : sessionId);
  if (!sessionId || home !== undefined) return;
  void homeOf(agentId).then((h) => {
    if (h === sessionId && visibleChat.peek().get(agentId) === sessionId) goHome(agentId);
  });
}

// Reads signals with peek() only: it runs inside watchClosed's effect too.
// fresh: a New chat with the agent, whose Bot Chat isn't shown.
function show(agentId: string, sessionId: string, fresh = false): void {
  const was = currentAgent.peek();
  const from = chatKey(was, visibleChat.peek().get(was));
  const to = chatKey(agentId, sessionId);
  const next = new Map(visibleChat.peek());
  if (sessionId) next.set(agentId, sessionId);
  else next.delete(agentId);
  const wasNew = newChatFor.peek() === was;
  // All in one render: Preact debounces the renders signal writes cause.
  visibleChat.value = next;
  currentAgent.value = agentId;
  newChatFor.value = fresh ? agentId : null;
  if (!wasNew) markViewed(from);
  if (!fresh) markViewed(to);
  if (agentId !== was) writeMeta("lastAgent", agentId);
  if (from === to) return;
  // A keystroke in the new chat's composer cancels the old one's pending save.
  const d = drafts.get(from);
  if (d !== undefined) writeMeta(`draft:${from}`, d);
  void fill(to, !!sessionId);
}

/** How many history pages a switch fetches at most to reach the chat's cache. */
export const GAP_PAGES = 4;

/** Brings in a chat's cache and, for a chat other than the Bot Chat, its newest history (see the top). */
async function fill(chat: string, newest: boolean): Promise<void> {
  try {
    if (cache) await loadChat(cache, chat);
  } catch {
    // The cache failed: the history page and live events still come.
  }
  if (!newest) return;
  try {
    // Its own chunk, as for paging (chat/MessageList.tsx, which recovers
    // from a chunk gone after a deploy): kept out of the first screen's preloads.
    const { fetchHistory, PAGE, resetPaging } = await import("../sync/history");
    const cached = messages.peek().get(chat) ?? [];
    // Only server rows: a local row's time says nothing of the transcript.
    const served = cached.filter((m) => !isLocal(m));
    const have = new Set(cached.map((m) => m.id));
    let rows: Message[] = [];
    for (let i = 0; ; i++) {
      const page = await fetchHistory(chat, rows[0]?.id ?? "", PAGE);
      if (page.length === 0) return;
      const top = rows.at(-1) ?? page.at(-1)!;
      rows = [...page, ...rows];
      mergeMessages(chat, page);
      // The newest cached row the fetched span should reach (rows after it
      // came live meanwhile): reached when the oldest fetched is no newer,
      // or a page has a row the cache has.
      const reach = served.findLast((m) => timeOf(m.createdAt) <= timeOf(top.createdAt));
      if (!reach || timeOf(page[0].createdAt) <= timeOf(reach.createdAt) || page.some((m) => have.has(m.id))) return;
      if (i + 1 === GAP_PAGES) {
        const from = timeOf(rows[0].createdAt);
        floors.set(chat, from);
        // Local and streaming rows stay: the up next tray and live text
        // follow them (so memory is set directly, out of the entry chunk).
        const kept = messages.peek().get(chat)!.filter((m) => timeOf(m.createdAt) >= from || isLocal(m) || m.state === "streaming");
        messages.value = new Map(messages.peek()).set(chat, kept);
        // A page back from a dropped row may have ended paging.
        resetPaging(chat);
        return;
      }
    }
  } catch {
    // Offline or unreachable: scrolling up asks again (sync/history.ts).
  }
}

const CLOSED: Record<ChatClosedReason, string> = {
  unreachable: "Couldn't keep this chat open",
  archived: "Chat archived",
  limit: "Close another chat first",
};

/**
 * The server closed a chat, or it was archived here. If it's an agent's
 * visible chat, that agent goes home; when it's on screen, with a toast.
 */
export function closeChat(agentId: string, sessionId: string, reason: ChatClosedReason): void {
  if (visibleChat.peek().get(agentId) !== sessionId) return;
  if (agentId === currentAgent.peek()) toast(CLOSED[reason]);
  goHome(agentId);
}

/** The agent shows its Bot Chat again: switched to, if it's the agent on screen. */
export function goHome(agentId: string): void {
  if (agentId === currentAgent.peek()) {
    switchChat(agentId, "");
    return;
  }
  const next = new Map(visibleChat.peek());
  next.delete(agentId);
  visibleChat.value = next;
}

/** Follows chatClosed frames (installed when the chunk loads): each frame once (closeChat reads nothing else reactively). */
export function watchClosed(): () => void {
  // A frame from before the chunk loaded is old news.
  const before = chatsFrame.peek();
  return effect(() => {
    const f = chatsFrame.value;
    if (f !== before && f?.t === "chatClosed") closeChat(f.agentId, f.sessionId, f.reason);
  });
}
