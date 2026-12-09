// Shared readings of the protocol's types, so each rule is written once:
// which tasks are live, which messages the chat hides, the step a task or a
// reply is on, and a state as a CSS class.

import type { Message, Step, Task } from "./protocol";

/** The key of a chat: the agent id for the Bot Chat, else `agentId/sessionId` (Go: protocol.ChatKey). */
export const chatKey = (agentId: string, sessionId?: string) => (sessionId ? `${agentId}/${sessionId}` : agentId);

/** Whether a chat key is an agent's Bot Chat. */
export const isBotChat = (chat: string) => !chat.includes("/");

/** The agent a chat key belongs to. */
export const agentOf = (chat: string) => chat.split("/")[0];

/** The key of the chat a message, prompt, task or status belongs to. */
export const keyOf = (x: { agentId: string; sessionId?: string }) => chatKey(x.agentId, x.sessionId);

/** Running, or waiting for the owner: not ended. */
export const isLiveTask = (t: Pick<Task, "state">) => t.state === "running" || t.state === "needs_you";

const waiting = (m: Pick<Message, "state">) => m.state === "queued" || m.state === "steering";

/** A user message Hermes holds in its queue, or is handing to the running reply (the up next tray). */
export const isWaitingMessage = (m: Pick<Message, "role" | "state">) => m.role === "user" && waiting(m);

/** Waiting (up next), cancelled or silent: not a row in the chat. */
export const isHiddenMessage = (m: Pick<Message, "state">) =>
  waiting(m) || m.state === "cancelled" || m.state === "silent";

/**
 * The step to show as current: the newest running one; else, with
 * `upcoming`, the next to do; else the last, unless text has arrived (a
 * reply's live line gives way to its text).
 */
export function currentStep(steps: readonly Step[] | undefined, hasText: boolean, upcoming = false): Step | undefined {
  if (!steps) return undefined;
  for (let i = steps.length - 1; i >= 0; i--) if (steps[i].state === "running") return steps[i];
  return (upcoming ? steps.find((s) => s.state === "pending") : undefined) ?? (hasText ? undefined : steps[steps.length - 1]);
}

/** A state as a class: "needs_you" → "is-needs-you". */
export const stateClass = (state: string) => `is-${state.replace("_", "-")}`;

/** The user asked for less motion. */
export const reducedMotion = () =>
  typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
