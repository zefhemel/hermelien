// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TaskCard, elapsedText, taskLine } from "./TaskCard";
import { task } from "./testTask";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  vi.useRealTimers();
});


describe("TaskCard", () => {
  it("shows running step and elapsed", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T10:01:05Z"));
    const onOpen = vi.fn();
    act(() => render(<TaskCard task={task()} onOpen={onOpen} />, host));
    expect(host.textContent).toContain("Find three cafés near the office");
    expect(host.querySelector(".task-line")?.textContent).toContain("Searching the web");
    expect(host.querySelector(".task-time")?.textContent).toBe("1m 5s");
    expect(host.querySelector(".task-dot.is-running")).not.toBeNull();
    // The clock keeps going while it runs.
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(host.querySelector(".task-time")?.textContent).toBe("1m 15s");
    act(() => host.querySelector<HTMLButtonElement>(".task-card")!.click());
    expect(onOpen).toHaveBeenCalledTimes(1);
  });

  it("never shows the command or path a step runs", () => {
    const t = task({ steps: [{ id: "1", tool: "terminal", detail: "rm -rf /tmp/x", state: "running" }] });
    act(() => render(<TaskCard task={t} onOpen={() => {}} />, host));
    expect(host.querySelector(".task-line")?.textContent).toBe("Running a command");
    expect(host.querySelector("code")).toBeNull();
  });

  it("ends with its summary and how long it took", () => {
    act(() =>
      render(
        <TaskCard
          task={task({ state: "done", summary: "Found three: A, B and C.", endedAt: "2026-12-08T10:00:42Z" })}
          onOpen={() => {}}
        />,
        host,
      ),
    );
    expect(host.querySelector(".task-line")?.textContent).toBe("Found three: A, B and C.");
    expect(host.querySelector(".task-time")?.textContent).toBe("42s");
    expect(host.querySelector(".task-dot.is-done")).not.toBeNull();
  });
});

describe("task lines", () => {
  it("names the step in plain words, a checklist item by its text", () => {
    expect(taskLine(task({ steps: [] }))).toBe("Working on it…");
    expect(taskLine(task({ state: "needs_you" }))).toBe("Waiting for you");
    expect(
      taskLine(
        task({
          kind: "turn",
          steps: [
            { id: "1", tool: "todo", detail: "Read the inbox", state: "done" },
            { id: "2", tool: "todo", detail: "Draft replies", state: "pending" },
          ],
        }),
      ),
    ).toBe("Draft replies");
    expect(taskLine(task({ state: "failed", summary: "" }))).toBe("Didn't finish");
    expect(taskLine(task({ state: "cancelled", summary: "" }))).toBe("Stopped");
    expect(taskLine(task({ state: "done", summary: "" }))).toBe("Finished");
  });

  it("formats elapsed time", () => {
    const t0 = Date.parse("2026-12-08T10:00:00Z");
    expect(elapsedText(task(), t0 + 400)).toBe("0s");
    expect(elapsedText(task(), t0 + 59_000)).toBe("59s");
    expect(elapsedText(task(), t0 + 3_725_000)).toBe("1h 2m");
    expect(elapsedText(task({ endedAt: "2026-12-08T10:02:00Z" }), t0 + 9e9)).toBe("2m 0s");
  });
});
