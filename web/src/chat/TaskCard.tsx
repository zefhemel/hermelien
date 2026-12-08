// A background task (a helper the agent started, or a command left running)
// as a card in the chat: its title, a state dot, what it is doing now (or how
// it ended) and how long it has taken. Tapping it opens the task sheet.

import { useEffect, useState } from "preact/hooks";
import type { Step, Task, TaskState } from "../protocol";
import { stepLabel } from "./activity";

const ENDED: Record<TaskState, string> = {
  running: "Working on it…",
  needs_you: "Waiting for you",
  done: "Finished",
  failed: "Didn't finish",
  cancelled: "Stopped",
};

export const STATE_WORD: Record<TaskState, string> = {
  running: "Running",
  needs_you: "Needs you",
  done: "Finished",
  failed: "Didn't finish",
  cancelled: "Stopped",
};

export const isLive = (t: Pick<Task, "state">) => t.state === "running" || t.state === "needs_you";

/** A step in plain words: a checklist item by its own text, a tool call by its phrase. */
export function stepText(s: Step): string {
  return s.tool === "todo" && s.detail ? s.detail : stepLabel(s);
}

/** The step a running task is on: the newest running one, else the next to do, else the last. */
export function nowStep(steps: readonly Step[] | undefined): Step | undefined {
  if (!steps || steps.length === 0) return undefined;
  for (let i = steps.length - 1; i >= 0; i--) if (steps[i].state === "running") return steps[i];
  return steps.find((s) => s.state === "pending") ?? steps[steps.length - 1];
}

/** The card's one line: what it is doing now, or how it ended. */
export function taskLine(t: Task): string {
  if (t.state === "running") {
    const s = nowStep(t.steps);
    return s ? stepText(s) : ENDED.running;
  }
  if (t.state === "needs_you") return ENDED.needs_you;
  return t.summary || ENDED[t.state];
}

const parse = (t: string | undefined) => {
  const v = t ? Date.parse(t) : NaN;
  return Number.isFinite(v) ? v : NaN;
};

/** "42s", "3m 5s", "1h 2m": since it started, until it ended (or now). */
export function elapsedText(t: Pick<Task, "startedAt" | "endedAt">, now = Date.now()): string {
  const start = parse(t.startedAt);
  if (Number.isNaN(start)) return "";
  const end = parse(t.endedAt);
  const s = Math.max(0, Math.floor(((Number.isNaN(end) ? now : end) - start) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  return `${Math.floor(m / 60)}h ${m % 60}m`;
}

/** The current time, ticking every second while `on`. */
export function useNow(on: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!on) return;
    setNow(Date.now());
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, [on]);
  return now;
}

export function TaskDot({ state }: { state: TaskState }) {
  return <span class={`task-dot is-${state.replace("_", "-")}`} aria-hidden="true" />;
}

export interface TaskCardProps {
  task: Task;
  onOpen: () => void;
}

export function TaskCard({ task, onOpen }: TaskCardProps) {
  const running = isLive(task);
  const now = useNow(running);
  const step = task.state === "running" ? nowStep(task.steps) : undefined;
  const code = step && step.tool !== "todo" ? step.detail : "";
  return (
    <button
      type="button"
      class={`task-card is-${task.state.replace("_", "-")}`}
      onClick={onOpen}
      aria-label={`${task.title}. ${STATE_WORD[task.state]}. Open`}
    >
      <span class="task-head">
        <TaskDot state={task.state} />
        <span class="task-title">{task.title}</span>
        <span class="task-time">{elapsedText(task, now)}</span>
      </span>
      <span class="task-line">
        <span class="task-line-text">{taskLine(task)}</span>
        {code && <code class="task-line-code">{code}</code>}
      </span>
    </button>
  );
}
