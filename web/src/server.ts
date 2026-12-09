// The server's own API (not the chat): login sessions (internal/auth). Version
// and self-upgrade (internal/update) are serverVersion.ts, in the server
// update's chunk. A request answered 401 flips needsLogin (api.ts).

import { signal } from "@preact/signals";
import { errorOf, needsLogin, noteUnauthorized } from "./api";

export { needsLogin, noteUnauthorized };

export interface SessionInfo {
  /** The login is on. */
  auth: boolean;
  /** This browser has a session (always true when the login is off). */
  authenticated: boolean;
}

type Fetch = typeof fetch;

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

/** POST /api/login. Throws an Error with a message to show. */
export async function login(username: string, password: string, f: Fetch = fetch): Promise<void> {
  let res: Response;
  try {
    res = await f("/api/login", {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify({ username, password }),
    });
  } catch {
    throw new Error("Couldn't reach Hermelien. Check your connection.");
  }
  if (!res.ok) throw await errorOf(res, "Couldn't log in");
}

/** POST /api/logout. */
export async function logout(f: Fetch = fetch): Promise<void> {
  const res = await f("/api/logout", { method: "POST" });
  if (!res.ok) throw await errorOf(res, "Couldn't log out");
}
