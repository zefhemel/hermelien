// What user actions that wait for the server share: SyncError, the
// connection they take (Requests) and client ids. The actions themselves
// (answer a prompt, act on a task or a waiting message) are the cards
// chunk's, in cardActions.ts.

import type { Connection } from "./connection";

/**
 * Why a request failed. `offline`: no open connection (or it dropped before
 * the ack, for a request that is not resent). `timeout`: no ack in time.
 * `refused`: the server said no; `message` is its words, and `result` is the
 * queue result when Hermes refused a queue action.
 */
export class SyncError extends Error {
  declare code: "offline" | "timeout" | "refused";
  declare result?: string;
  constructor(code: "offline" | "timeout" | "refused", message: string = code, result?: string) {
    super(message);
    Object.assign(this, { code, result });
  }
}

/** What an action needs of the connection. */
export type Requests = Pick<Connection, "request">;

export function newClientId(): string {
  const c = globalThis.crypto;
  if (c?.randomUUID) return c.randomUUID();
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

/** The connection before there is one, and after it is gone: every request fails offline. */
export const offlineConn: Requests = { request: () => Promise.reject<never>(new SyncError("offline")) };

