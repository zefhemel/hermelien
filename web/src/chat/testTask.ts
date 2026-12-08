// A task for tests (not part of the app).

import type { Task } from "../protocol";

export function task(over: Partial<Task> = {}): Task {
  return {
    id: "t:sa1",
    agentId: "default",
    kind: "subagent",
    state: "running",
    title: "Find three cafés near the office",
    summary: "",
    steps: [
      { id: "s1", tool: "terminal", detail: "ls -la", state: "done" },
      { id: "s2", tool: "web_search", detail: "cafés near Dam", state: "running" },
    ],
    startedAt: "2026-12-08T10:00:00Z",
    canSteer: true,
    canStop: true,
    messageId: "a1",
    ...over,
  };
}
