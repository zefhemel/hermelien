// The menu's state across launches, installed when the chunk loads: on a
// wide screen, open or closed is remembered per device (meta menuPinned,
// read at launch by main.tsx). Narrowing the window closes the overlay;
// widening it brings the sidebar back as remembered. And the chat shown
// counts as viewed when the app goes to the background (the unread dot).

import { effect } from "@preact/signals";
import { currentAgent, currentChatKey, menuOpen } from "../store/chat";
import { getMeta, setMeta } from "../store/db";
import { cacheDB } from "./cache";
import { markViewed } from "./viewed";

/** Wide enough for the sidebar: src/chat/lazyChats.ts's, copied so the entry can keep it inlined. */
export const WIDE = "(min-width: 900px)";

export function installMenu(): () => void {
  if (typeof matchMedia !== "function") return () => {};
  const mq = matchMedia(WIDE);
  const onChange = () => {
    if (!mq.matches) {
      menuOpen.value = false;
      return;
    }
    void cacheDB()
      .then((db) => (db ? getMeta(db, "menuPinned") : undefined))
      .then((pinned) => {
        if (mq.matches) menuOpen.value = pinned !== false;
      });
  };
  mq.addEventListener("change", onChange);
  const stop = effect(() => {
    const open = menuOpen.value;
    if (mq.matches) void cacheDB().then((db) => db && setMeta(db, "menuPinned", open));
  });
  const onHide = () => {
    if (document.visibilityState === "hidden") markViewed(currentChatKey(currentAgent.peek()));
  };
  document.addEventListener("visibilitychange", onHide);
  return () => {
    mq.removeEventListener("change", onChange);
    stop();
    document.removeEventListener("visibilitychange", onHide);
  };
}
