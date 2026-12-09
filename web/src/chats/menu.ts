// The menu's state across launches, installed when the chunk loads: on a
// wide screen, shown or hidden is remembered per device (localStorage
// MENU_KEY, read at launch by main.tsx). Narrowing the window closes the
// overlay; widening it brings the sidebar back as remembered. And the chat
// shown counts as viewed when the app goes to the background (the unread dot).

import { effect } from "@preact/signals";
import { MENU_KEY, menuAtLaunch } from "../chat/lazyChats";
import { currentAgent, currentChatKey, menuOpen } from "../store/chat";
import { newChatFor } from "./switch";
import { markViewed } from "./viewed";

/** Wide enough for the sidebar: src/chat/lazyChats.ts's, copied so the entry can keep it inlined. */
export const WIDE = "(min-width: 900px)";

export function installMenu(): () => void {
  if (typeof matchMedia !== "function") return () => {};
  const mq = matchMedia(WIDE);
  const onChange = () => (menuOpen.value = mq.matches && menuAtLaunch());
  mq.addEventListener("change", onChange);
  const stop = effect(() => {
    const open = menuOpen.value;
    if (!mq.matches) return;
    try {
      localStorage.setItem(MENU_KEY, open ? "1" : "0");
    } catch {
      // no storage (some private modes): not remembered
    }
  });
  const onHide = () => {
    const a = currentAgent.peek();
    // A New chat shows none of the agent's chats.
    if (document.visibilityState === "hidden" && newChatFor.peek() !== a) markViewed(currentChatKey(a));
  };
  document.addEventListener("visibilitychange", onHide);
  return () => {
    mq.removeEventListener("change", onChange);
    stop();
    document.removeEventListener("visibilitychange", onHide);
  };
}
