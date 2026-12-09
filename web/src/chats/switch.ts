// Switching chats (spec "Switching"): the chat shown for an agent
// (visibleChat), and the agent itself when it's another one, which is
// remembered as lastAgent. sync/connection.ts tells the server (a view
// frame) whenever the chat shown changes.
//
// The draft is per chat (chat/drafts.ts): the chat left keeps its draft, and
// the chat shown starts from its own, loaded first. Then the chat's cached
// messages, prompts and tasks come from IndexedDB, and for a chat other than
// the Bot Chat its newest history page; live events take over from there.
// Everything is merged by id, so whatever came first stays (load.ts).
//
// A chat the server closes (chatClosed) while it's shown goes home, with a
// toast; so does a chat archived here.

import { effect } from "@preact/signals";
import { drafts } from "../chat/drafts";
import { chatKey } from "../model";
import type { ChatClosedReason } from "../protocol";
import { chatsFrame, currentAgent, mergeMessages, visibleChat } from "../store/chat";
import { cache } from "../store/db";
import { readMeta, writeMeta } from "./cache";
import { homeOf, knownHome } from "./info";
import { loadChat } from "./load";
import { toast } from "./toast";
import { markViewed } from "./viewed";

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
function show(agentId: string, sessionId: string): void {
  const was = currentAgent.peek();
  const from = chatKey(was, visibleChat.peek().get(was));
  const to = chatKey(agentId, sessionId);
  const next = new Map(visibleChat.peek());
  if (sessionId) next.set(agentId, sessionId);
  else next.delete(agentId);
  // Both in one render: Preact debounces the renders signal writes cause.
  visibleChat.value = next;
  currentAgent.value = agentId;
  markViewed(from);
  markViewed(to);
  if (agentId !== was) writeMeta("lastAgent", agentId);
  if (from === to) return;
  // A keystroke in the new chat's composer cancels the old one's pending save.
  const d = drafts.get(from);
  if (d !== undefined) writeMeta(`draft:${from}`, d);
  void fill(to, !!sessionId);
}

/** Brings in a chat's cache and, for a chat other than the Bot Chat, its newest history page. */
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
    const { fetchHistory, PAGE } = await import("../sync/history");
    mergeMessages(chat, await fetchHistory(chat, "", PAGE));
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
