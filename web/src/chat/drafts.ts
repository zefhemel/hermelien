// The composer's draft per chat. Each keystroke's text is kept here at once
// and saved (meta `draft:<chat key>`, so the Bot Chat's is `draft:<agentId>`)
// a moment later, under the chat it was typed for, even if the chat shown
// changes meanwhile. Switching chat (src/chats/switch.ts) saves the old
// chat's draft and puts the new one's here first: the composer starts from
// it (ChatView keys it by chat).

import { currentAgent, currentChatKey } from "../store/chat";

/** Drafts this run, by chat key. */
export const drafts = new Map<string, string>();

/** onDraft for the composer: keeps the text, and saves it `ms` after the last keystroke. */
export function draftSaver(save: (chat: string, text: string) => unknown, ms = 400): (text: string) => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  return (text) => {
    const a = currentChatKey(currentAgent.peek());
    drafts.set(a, text);
    clearTimeout(timer);
    timer = setTimeout(() => save(a, text), ms);
  };
}
