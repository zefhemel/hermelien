// Switching chats, minimal for now: the chat shown for an agent (visibleChat),
// and the agent itself when it's another one, which is remembered as
// lastAgent. Switching agent saves the old agent's draft and loads the new
// one's first, so the composer starts from it (chat/drafts.ts). Task 10 adds
// the view frame, the chat's cached messages and its newest history page.

import { drafts } from "../chat/drafts";
import { chatKey } from "../model";
import { currentAgent, currentChatKey, visibleChat } from "../store/chat";
import { readMeta, writeMeta } from "./cache";
import { markViewed } from "./viewed";

/** Shows the chat: sessionId "" is the agent's Bot Chat. */
export function switchChat(agentId: string, sessionId: string): void {
  if (agentId === currentAgent.peek() || drafts.has(agentId)) {
    show(agentId, sessionId);
    return;
  }
  // The meta key is main.tsx's draftKey.
  void readMeta(`draft:${agentId}`).then((d) => {
    if (!drafts.has(agentId)) drafts.set(agentId, d ?? "");
    show(agentId, sessionId);
  });
}

function show(agentId: string, sessionId: string): void {
  const was = currentAgent.peek();
  const from = currentChatKey(was);
  const next = new Map(visibleChat.peek());
  if (sessionId) next.set(agentId, sessionId);
  else next.delete(agentId);
  // Both in one render: Preact debounces the renders signal writes cause.
  visibleChat.value = next;
  currentAgent.value = agentId;
  markViewed(from);
  markViewed(chatKey(agentId, sessionId));
  if (agentId === was) return;
  // A keystroke in the new agent's composer cancels the old one's pending save.
  const d = drafts.get(was);
  if (d !== undefined) writeMeta(`draft:${was}`, d);
  writeMeta("lastAgent", agentId);
}
