// Requests to Hermelien's own HTTP API. When the login is on, everything but
// the app shell needs a session: any request answered 401 calls
// noteUnauthorized(), which flips needsLogin, and the app then shows the login
// form instead of reconnecting forever.

import { signal } from "@preact/signals";

/** The server wants a login: show the login form. */
export const needsLogin = signal(false);

export function noteUnauthorized(): void {
  needsLogin.value = true;
}

/** The error a failed response names in its body ({"error": …}), else "<fallback> (HTTP <status>)." */
export async function errorOf(res: Response, fallback: string): Promise<Error> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body.error) return new Error(body.error);
  } catch {
    // not JSON
  }
  return new Error(`${fallback} (HTTP ${res.status}).`);
}

export interface ApiInit extends RequestInit {
  /** The error text of a failed response that names none (see errorOf). */
  fallback?: string;
  /** Overridable for tests. */
  fetch?: typeof fetch;
}

/**
 * Fetches an API path and returns its JSON body (undefined when it has none).
 * A 401 notes the missing login; a failed response throws errorOf's error. A
 * network failure throws fetch's own error.
 */
export async function apiFetch<T>(path: string, init: ApiInit = {}): Promise<T> {
  const { fallback = "Request failed", fetch: f = fetch, ...req } = init;
  const res = await f(path, req);
  if (res.status === 401) noteUnauthorized();
  if (!res.ok) throw await errorOf(res, fallback);
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}
