// Logging out (the bot sheet's "Log out", when the server has a login): in
// the cards chunk with the bot sheet, already loaded whenever the button
// shows, so nothing is fetched when it's tapped; out of the first screen.

import { errorOf } from "./api";
import { AVATAR_CACHE } from "./avatarCache";
import { LOOK_KEY } from "./chat/look";
import type { Fetch } from "./server";
import { deleteDB } from "./store/db";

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

/**
 * Logs out, then closes what the app holds open (close: its connection and
 * cache), forgets this device's copy of the chat, and reloads (onto the
 * login form).
 */
export async function logOut(close: () => void = () => {}): Promise<void> {
  try {
    await logout();
  } catch {
    // Offline: the session cookie is cleared server-side next time; still forget locally.
  }
  close();
  await deleteLocalData();
  location.reload();
}
