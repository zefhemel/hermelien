// The navigation menu (src/chats/) is its own chunk, with its CSS, so it
// stays out of the first-screen budget: loaded when the menu opens, which on a
// wide screen with the menu pinned is right after the first paint (ChatView).
// Until then the menu's slot is empty. This loader lives outside src/chats/:
// nothing there may be in the entry's static graph (scripts/check-size.mjs).

import { lazy } from "../lazy";

export const [chatsModule, loadChats] = lazy(() => import("../chats/chats"));

/** Wide enough for the menu to sit beside the chat (also in chrome.css and chats.css). */
export const WIDE = "(min-width: 900px)";

/** Where this device keeps whether the sidebar is shown ("0": hidden). */
export const MENU_KEY = "hermelien:menu";

/** Whether the menu opens at launch: on a wide screen, unless this device hid it. */
export function menuAtLaunch(): boolean {
  try {
    return localStorage.getItem(MENU_KEY) !== "0" && matchMedia(WIDE).matches;
  } catch {
    return false;
  }
}
