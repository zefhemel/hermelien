// The words the user sees when a request to the server fails. The sync layer
// reports typed errors (SyncError); this maps them to copy.

import { SyncError } from "../sync/actions";

export const OFFLINE_COPY = "You're offline";
export const REQUEST_TIMEOUT_COPY = "Couldn't send that. Try again.";

/** What a queue action's refused result says (the server's copy, actions.go). */
export const QUEUE_REFUSAL_COPY: Record<string, string> = {
  started: "It already started.",
  unavailable: "It can't take that right now.",
};

/** The message to show for a failed request; `fallback` when it has none. */
export function errorCopy(e: unknown, fallback: string): string {
  if (e instanceof SyncError) {
    if (e.code === "offline") return OFFLINE_COPY;
    if (e.code === "timeout") return REQUEST_TIMEOUT_COPY;
    const refusal = e.result ? QUEUE_REFUSAL_COPY[e.result] : undefined;
    if (refusal) return refusal;
  }
  return e instanceof Error && e.message ? e.message : fallback;
}
