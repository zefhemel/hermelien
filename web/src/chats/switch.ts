// Switching chats, minimal for now: the chat shown for an agent (visibleChat),
// and the agent itself when it's another one, which is remembered as
// lastAgent. Task 10 adds the view frame, the chat's cached messages and its
// newest history page.

import { agentOf, chatKey } from "../model";
import { currentAgent, currentChatKey, visibleChat } from "../store/chat";
import { setMeta } from "../store/db";
import { cacheDB } from "./cache";
import { markViewed } from "./viewed";

/** Shows the chat: sessionId "" is the agent's Bot Chat. */
export function switchChat(agentId: string, sessionId: string): void {
  const from = currentChatKey(currentAgent.peek());
  const next = new Map(visibleChat.peek());
  if (sessionId) next.set(agentId, sessionId);
  else next.delete(agentId);
  // Both in one render: Preact debounces the renders signal writes cause.
  visibleChat.value = next;
  currentAgent.value = agentId;
  markViewed(from);
  markViewed(chatKey(agentId, sessionId));
  if (agentId !== agentOf(from)) void cacheDB().then((db) => db && setMeta(db, "lastAgent", agentId));
}
