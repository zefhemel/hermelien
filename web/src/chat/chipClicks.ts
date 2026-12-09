// A tap on an @session chip naming a served chat (a button with data-agent
// and data-session, refs.ts and RefText.tsx) opens that chat through the
// chats chunk, loading it if needed. One listener on the document covers chips
// in agent markdown (innerHTML) and in user text alike. Part of the cards
// chunk (cards.ts), which installs it.

import { chatsModule, loadChats } from "./lazyChats";

function onClick(e: MouseEvent): void {
  const chip = (e.target as Element | null)?.closest?.<HTMLElement>("button.ref-chip[data-session]");
  const { agent, session } = chip?.dataset ?? {};
  if (!agent || !session) return;
  void loadChats().then(() => chatsModule.peek()?.openRef(agent, session));
}

/** Listens for chip taps; returns the uninstall. */
export function installChipClicks(): () => void {
  document.addEventListener("click", onClick);
  return () => document.removeEventListener("click", onClick);
}
