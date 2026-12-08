// When to offer notifications: at a moment that needs the owner (a new open
// approval or question, a new live subagent or process) while the app is in
// front, on a device that can still be asked, until "Not now".

import { isLiveTask } from "../model";
import type { Prompt, Task } from "../protocol";
import { getPushKey } from "./api";
import type { PushSupport } from "./client";

/** Set to "dismissed" by the banner's "Not now". */
export const OFFER_KEY = "hermelien:push-offer";

/** Ids of open approvals and questions and live subagents and processes. */
export function momentIds(prompts: readonly Prompt[], tasks: readonly Task[]): Set<string> {
  const ids = new Set<string>();
  for (const p of prompts) if (p.state === "open" && (p.kind === "approval" || p.kind === "question")) ids.add(p.id);
  for (const t of tasks) if (isLiveTask(t) && (t.kind === "subagent" || t.kind === "process")) ids.add(t.id);
  return ids;
}

/** Whether now has an id before hadn't. */
export function isMoment(before: ReadonlySet<string>, now: ReadonlySet<string>): boolean {
  for (const id of now) if (!before.has(id)) return true;
  return false;
}

export function shouldOffer(s: { support: PushSupport; dismissed: boolean; moment: boolean; visible: boolean; serverOn: boolean }): boolean {
  return s.support === "default" && !s.dismissed && s.moment && s.visible && s.serverOn;
}

export function offerDismissed(): boolean {
  try {
    return localStorage.getItem(OFFER_KEY) === "dismissed";
  } catch {
    return false;
  }
}

export function dismissOffer(): void {
  try {
    localStorage.setItem(OFFER_KEY, "dismissed");
  } catch {
    // Storage blocked: hidden until reload.
  }
}

let onServer: Promise<boolean> | null = null;

/**
 * Whether the server sends pushes (it has a key): asked once. A failure
 * (push off, offline) answers false and is asked again next time.
 */
export function pushOnServer(): Promise<boolean> {
  onServer ??= getPushKey().then(
    () => true,
    () => {
      onServer = null;
      return false;
    },
  );
  return onServer;
}

/** Forgets pushOnServer's answer (for tests). */
export function forgetPushOnServer(): void {
  onServer = null;
}
