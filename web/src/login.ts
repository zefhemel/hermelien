// Logging in (POST /api/login): in the login form's chunk (LoginView.tsx),
// out of the first screen, which only asks whether a login is needed
// (server.ts).

import { errorOf } from "./api";
import type { Fetch } from "./server";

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
