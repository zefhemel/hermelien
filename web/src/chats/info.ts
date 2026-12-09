// What the chats chunk knows of each chat (by chat key): its row from the
// sessions list, for the title line, the composer and Activity's labels. Filled
// by every page the menu loads, and, for a chat not seen in one yet (a deep
// link, or a chat opened before a reload), by the agent's first page, asked
// once.

import { signal } from "@preact/signals";
import { chatKey } from "../model";
import type { SessionSummary } from "../protocol";
import { listSessions } from "./api";

export const chatInfo = signal<ReadonlyMap<string, SessionSummary>>(new Map());

/** Agents whose first page was asked for here. */
const asked = new Set<string>();

/** Each agent's Bot Chat session id, from a page that listed it. */
const homes = new Map<string, string>();

/** Keeps the rows of a page of the agent's chats. */
export function remember(agentId: string, rows: readonly SessionSummary[]): void {
  const next = new Map(chatInfo.peek());
  for (const r of rows) {
    if (r.home) homes.set(agentId, r.id);
    else next.set(chatKey(agentId, r.id), r);
  }
  chatInfo.value = next;
}

/** The agent's Bot Chat session id, if a page has listed it. */
export const knownHome = (agentId: string): string | undefined => homes.get(agentId);

/**
 * The agent's Bot Chat session id: known from a page, else from its first
 * page (the Bot Chat comes first), asked for now. Undefined when that fails.
 */
export async function homeOf(agentId: string): Promise<string | undefined> {
  if (!homes.has(agentId)) {
    try {
      remember(agentId, (await listSessions(agentId)).sessions);
    } catch {
      // Offline or unreachable: not known.
    }
  }
  return homes.get(agentId);
}

/** A chat's row, if known; else the agent's first page is asked for (once), and it may come. */
export function infoOf(agentId: string, sessionId: string): SessionSummary | undefined {
  const row = chatInfo.value.get(chatKey(agentId, sessionId));
  if (!row && !asked.has(agentId)) {
    asked.add(agentId);
    listSessions(agentId).then(
      (p) => remember(agentId, p.sessions),
      () => asked.delete(agentId),
    );
  }
  return row;
}

/** Lists the agent's first page anew (Activity, for which chats are open now). */
export function refreshInfo(agentId: string): void {
  listSessions(agentId).then(
    (p) => remember(agentId, p.sessions),
    () => {},
  );
}

/** Whether the chat's row says the server no longer holds it open. */
export const knownClosed = (chat: string): boolean => chatInfo.value.get(chat)?.open === false;

/** The Bot Chat's label in the menu, above the chat and in Activity (Hermelien's word; the session keeps its name). */
export const MAIN_CHAT = "Main chat";

/** A chat's title for labels: Main chat for the Bot Chat, "Untitled" while none is known. */
export function chatTitle(chat: string): string {
  const [agentId, sessionId] = chat.split("/");
  return sessionId ? infoOf(agentId, sessionId)?.title || "Untitled" : MAIN_CHAT;
}

/** For tests. */
export function resetInfo(): void {
  chatInfo.value = new Map();
  asked.clear();
  homes.clear();
}
