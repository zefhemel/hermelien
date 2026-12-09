// The sessions REST API (internal/server/sessions.go): an agent's chats,
// creating one, and archiving one.

import { apiFetch } from "../api";
import type { SessionPage } from "../protocol";
import { newClientId } from "../sync/actions";

const base = (agentId: string) => `/api/agents/${encodeURIComponent(agentId)}/sessions`;

export interface SessionQuery {
  q?: string;
  cursor?: string;
  limit?: number;
}

/** A page of the agent's chats, the Bot Chat first on the first page. */
export function listSessions(agentId: string, { q, cursor, limit }: SessionQuery = {}): Promise<SessionPage> {
  const p = new URLSearchParams();
  if (q) p.set("q", q);
  if (cursor) p.set("cursor", cursor);
  if (limit) p.set("limit", String(limit));
  const qs = p.toString();
  return apiFetch<SessionPage>(qs ? `${base(agentId)}?${qs}` : base(agentId), {
    headers: { Accept: "application/json" },
    fallback: "Couldn't load chats",
  });
}

/** Archives a chat, or restores it (archived false). */
export async function archiveSession(agentId: string, sessionId: string, archived: boolean): Promise<void> {
  await apiFetch<unknown>(`${base(agentId)}/${encodeURIComponent(sessionId)}/archive`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ archived, requestId: newClientId() }),
    fallback: archived ? "Couldn't archive" : "Couldn't restore",
  });
}

/**
 * Creates a chat (untitled: Hermes titles it from its first message) and
 * returns its session id. A retry with the same requestId gets the same chat.
 */
export async function createSession(agentId: string, requestId: string): Promise<string> {
  const { id } = await apiFetch<{ id: string }>(base(agentId), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ requestId }),
    fallback: "Couldn't start a new chat",
  });
  return id;
}
