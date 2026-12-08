// Titles for @session chips, looked up once per ref through the server
// (GET /api/sessions/title) and kept for the page's life. A title arriving
// replaces the map, so only the chips that read it re-render. Part of the
// cards chunk (cards.ts).

import { signal, type Signal } from "@preact/signals";
import { apiFetch } from "../api";

/** Known titles by titleKey(agentId, ref); "" when the server knows none. */
export const sessionTitles: Signal<Map<string, string>> = signal(new Map());

const asked = new Set<string>();

export function titleKey(agentId: string, ref: string): string {
  return `${agentId}\n${ref}`;
}

/**
 * Fetches a session ref's title unless it is known or on its way. An empty
 * answer is kept too; a failed request keeps nothing, so a later render asks again.
 */
export function requestSessionTitle(agentId: string, ref: string): void {
  const key = titleKey(agentId, ref);
  if (asked.has(key) || sessionTitles.peek().has(key)) return;
  asked.add(key);
  const q = new URLSearchParams({ agentId, ref });
  apiFetch<{ title?: string }>(`/api/sessions/title?${q}`).then(
    (res) => {
      const next = new Map(sessionTitles.peek());
      next.set(key, res?.title ?? "");
      sessionTitles.value = next;
    },
    () => asked.delete(key),
  );
}
