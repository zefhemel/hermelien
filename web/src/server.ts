// The server's own API (not the chat): login sessions (internal/auth) and
// version / self-upgrade (internal/update).
//
// When the login is on, everything but the app shell needs a session. Any
// request answered 401 calls noteUnauthorized(), which flips needsLogin: the
// app then shows the login form instead of reconnecting forever.

import { signal } from "@preact/signals";

export interface SessionInfo {
  /** The login is on. */
  auth: boolean;
  /** This browser has a session (always true when the login is off). */
  authenticated: boolean;
}

export interface VersionInfo {
  version: string;
  buildTime?: string;
  latest?: { version: string; publishedAt: string };
  updateAvailable: boolean;
}

type Fetch = typeof fetch;

/** What /api/session said last; null until it answered. */
export const session = signal<SessionInfo | null>(null);

/** The server wants a login: show the login form. */
export const needsLogin = signal(false);

export function noteUnauthorized(): void {
  needsLogin.value = true;
}

async function errorOf(res: Response, fallback: string): Promise<Error> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body.error) return new Error(body.error);
  } catch {
    // not JSON
  }
  return new Error(`${fallback} (HTTP ${res.status}).`);
}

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

/** GET /api/version; null when unreachable or not allowed (401 also notes it). */
export async function fetchVersion(f: Fetch = fetch): Promise<VersionInfo | null> {
  let res: Response;
  try {
    res = await f("/api/version", { headers: { Accept: "application/json" }, cache: "no-store" });
  } catch {
    return null;
  }
  if (res.status === 401) noteUnauthorized();
  if (!res.ok) return null;
  return (await res.json()) as VersionInfo;
}

/** POST /api/upgrade: resolves with the installed version once the server has replaced itself (it restarts next). */
export async function startUpgrade(f: Fetch = fetch): Promise<string> {
  let res: Response;
  try {
    res = await f("/api/upgrade", { method: "POST", headers: { Accept: "application/json" } });
  } catch {
    throw new Error("Couldn't reach Hermelien.");
  }
  if (res.status === 401) noteUnauthorized();
  if (!res.ok) throw await errorOf(res, "The update failed");
  const body = (await res.json()) as { version: string };
  return body.version;
}
