// The composer's draft per agent. Each keystroke's text is kept here at once
// and saved (meta `draft:<agentId>`) a moment later, under the agent it was
// typed for, even if the agent shown changes meanwhile. Switching agent
// (src/chats/switch.ts) saves the old agent's draft and puts the new one's
// here first: the composer starts from it (ChatView keys it by agent).

import { currentAgent } from "../store/chat";

/** Drafts this run, by agent id. */
export const drafts = new Map<string, string>();

/** onDraft for the composer: keeps the text, and saves it `ms` after the last keystroke. */
export function draftSaver(save: (agentId: string, text: string) => unknown, ms = 400): (text: string) => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  return (text) => {
    const a = currentAgent.peek();
    drafts.set(a, text);
    clearTimeout(timer);
    timer = setTimeout(() => save(a, text), ms);
  };
}
