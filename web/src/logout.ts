// Logging out (the bot sheet's "Log out", when the server has a login): its
// own chunk, as most servers have none (main.tsx).

import { errorOf } from "./api";
import { AVATAR_CACHE } from "./avatarCache";
import { LOOK_KEY } from "./chat/look";
import type { Fetch } from "./server";
import { deleteDB, type DB } from "./store/db";
import type { Connection } from "./sync/connection";

/** POST /api/logout. */
export async function logout(f: Fetch = fetch): Promise<void> {
  const res = await f("/api/logout", { method: "POST" });
  if (!res.ok) throw await errorOf(res, "Couldn't log out");
}

/** Forgets this device's copy of the chat (on logout). */
async function deleteLocalData(): Promise<void> {
  await deleteDB();
  try {
    await caches.delete(AVATAR_CACHE);
  } catch {
    // no Cache API (insecure context)
  }
  localStorage.removeItem(LOOK_KEY);
}

/** Logs out, forgets this device's copy of the chat, and reloads (onto the login form). */
export async function logOut(conn: Connection | null, db: DB | null): Promise<void> {
  try {
    await logout();
  } catch {
    // Offline: the session cookie is cleared server-side next time; still forget locally.
  }
  conn?.close();
  db?.close();
  await deleteLocalData();
  location.reload();
}
