// The navigation menu (src/chats/) is its own chunk, with its CSS, so it
// stays out of the first-screen budget: loaded when the menu opens, which on a
// wide screen with the menu pinned is right after the first paint (ChatView).
// Until then the menu's slot is empty. This loader lives outside src/chats/:
// nothing there may be in the entry's static graph (scripts/check-size.mjs).

import { lazy } from "../lazy";

export const [chatsModule, loadChats] = lazy(() => import("../chats/chats"));

/** Wide enough for the menu to sit beside the chat (also in chrome.css and chats.css). */
export const WIDE = "(min-width: 900px)";

/** Whether the menu opens at launch: on a wide screen, unless this device unpinned it. */
export const menuAtLaunch = (pinned: boolean | undefined) => pinned !== false && matchMedia(WIDE).matches;
