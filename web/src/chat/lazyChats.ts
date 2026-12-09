// The navigation menu (src/chats/) is its own chunk, with its CSS, so it
// stays out of the first-screen budget: loaded when the menu opens, which on a
// wide screen with the menu pinned is right after the first paint (ChatView).
// Until then the menu's slot is empty. This loader lives outside src/chats/:
// nothing there may be in the entry's static graph (scripts/check-size.mjs).

import { lazy } from "../lazy";

export const [chatsModule, loadChats] = lazy(() => import("../chats/chats"));

/**
 * The window's keydown (main.tsx): ⌘⇧O (Ctrl+Shift+O off a Mac) starts a
 * New chat with the agent on screen, the chunk loaded first if need be; O by
 * its place on a layout without Latin letters. Not while an IME composes. The
 * chunk's newChat ignores it on the login form and under a sheet.
 */
export function newChatKey(e: KeyboardEvent): void {
  if (e.shiftKey && (/^[a-z]$/i.test(e.key) ? /o/i.test(e.key) : e.code == "KeyO") && !e.isComposing && (/Mac|iP/.test(navigator.platform) ? e.metaKey : e.ctrlKey)) {
    e.preventDefault();
    void loadChats().then(() => chatsModule.peek()?.newChat());
  }
}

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
