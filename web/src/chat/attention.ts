// What wants the owner's attention: open prompts ("needs you") and live
// background work ("running"). Feeds the pill under the bot's name.

import type { Prompt, Task } from "../protocol";

export interface Attention {
  needsYou: number;
  running: number;
}

export function attentionOf(prompts: readonly Prompt[], tasks: readonly Task[]): Attention {
  let needsYou = 0;
  let running = 0;
  for (const p of prompts) if (p.state === "open") needsYou++;
  for (const t of tasks) if (t.state === "running" || t.state === "needs_you") running++;
  return { needsYou, running };
}
