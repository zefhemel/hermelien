// The server's own API (not the chat): login sessions (internal/auth).
// Logging in and out are login.ts and logout.ts, out of the first screen;
// version and self-upgrade (internal/update) are serverVersion.ts, in the
// server update's chunk. A request answered 401 flips needsLogin (api.ts).

import { signal } from "@preact/signals";
import { needsLogin, noteUnauthorized } from "./api";

export { needsLogin, noteUnauthorized };

export interface SessionInfo {
  /** The login is on. */
  auth: boolean;
  /** This browser has a session (always true when the login is off). */
  authenticated: boolean;
}

export type Fetch = typeof fetch;

/** What /api/session said last; null until it answered. */
export const session = signal<SessionInfo | null>(null);

/** GET /api/session; null when the server can't be reached. Updates `session` and `needsLogin`. */
export async function fetchSession(f: Fetch = fetch): Promise<SessionInfo | null> {
  let res: Response;
  try {
    res = await f("/api/session", { headers: { Accept: "application/json" }, cache: "no-store" });
  } catch {
    return null;
  }
  if (!res.ok) return null;
  const s = (await res.json()) as SessionInfo;
  session.value = s;
  if (s.auth && !s.authenticated) noteUnauthorized();
  return s;
}
