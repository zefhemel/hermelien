// A background task (a helper the agent started, or a command left running)
// as a card in the chat: its title, a state dot, what it is doing now (or how
// it ended) and how long it has taken. Tapping it opens the task sheet.

import { useEffect, useState } from "preact/hooks";
import { currentStep, isLiveTask, stateClass } from "../model";
import { timeOf } from "../time";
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

/** A step in plain words: a checklist item by its own text, a tool call by its phrase. */
export function stepText(s: Step): string {
  return s.tool === "todo" && s.detail ? s.detail : stepLabel(s);
}

/** The card's one line: what it is doing now, or how it ended. */
export function taskLine(t: Task): string {
  if (t.state === "running") {
    // The step it is on: the newest running one, else the next to do, else the last.
    const s = currentStep(t.steps, false, true);
    return s ? stepText(s) : ENDED.running;
  }
  if (t.state === "needs_you") return ENDED.needs_you;
  return t.summary || ENDED[t.state];
}

/** "42s", "3m 5s", "1h 2m": since it started, until it ended (or now). */
export function elapsedText(t: Pick<Task, "startedAt" | "endedAt">, now = Date.now()): string {
  const start = timeOf(t.startedAt);
  if (!start) return "";
  const s = Math.max(0, Math.floor(((timeOf(t.endedAt) || now) - start) / 1000));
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
  return <span class={`task-dot ${stateClass(state)}`} aria-hidden="true" />;
}

export interface TaskCardProps {
  task: Task;
  onOpen: () => void;
}

export function TaskCard({ task, onOpen }: TaskCardProps) {
  const running = isLiveTask(task);
  const now = useNow(running);
  return (
    <button
      type="button"
      class={`task-card ${stateClass(task.state)}`}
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
      </span>
    </button>
  );
}
