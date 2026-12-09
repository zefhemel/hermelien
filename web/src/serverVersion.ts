// The server's version and self-upgrade (internal/update), for the server
// update (chat/UpdateNotice.tsx), which loads as its own chunk. A request
// answered 401 flips needsLogin (api.ts).

import { apiFetch } from "./api";

export interface VersionInfo {
  version: string;
  buildTime?: string;
  latest?: { version: string; publishedAt: string };
  updateAvailable: boolean;
}

type Fetch = typeof fetch;

/** GET /api/version; null when unreachable or not allowed (401 also notes it). */
export async function fetchVersion(f: Fetch = fetch): Promise<VersionInfo | null> {
  try {
    return await apiFetch<VersionInfo>("/api/version", { headers: { Accept: "application/json" }, cache: "no-store", fetch: f });
  } catch {
    return null;
  }
}

/** POST /api/upgrade: resolves with the installed version once the server has replaced itself (it restarts next). */
export async function startUpgrade(f: Fetch = fetch): Promise<string> {
  const fetchOrFail: Fetch = (...a) => f(...a).catch(() => Promise.reject(new Error("Couldn't reach Hermelien.")));
  const body = await apiFetch<{ version: string }>("/api/upgrade", {
    method: "POST",
    headers: { Accept: "application/json" },
    fallback: "The update failed",
    fetch: fetchOrFail,
  });
  return body.version;
}
