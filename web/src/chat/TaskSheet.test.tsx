// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Task, TaskAction } from "../protocol";
import { TaskSheet } from "./TaskSheet";
import { task } from "./testTask";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
});

const buttons = () => [...host.querySelectorAll<HTMLButtonElement>("button")];
const button = (label: string) => buttons().find((b) => b.textContent?.trim() === label);
const click = async (el: Element | undefined) => {
  if (!el) throw new Error("no such element");
  await act(async () => (el as HTMLElement).click());
};

function show(t: Task, online = true, result: Promise<void> = Promise.resolve()) {
  const onAction = vi.fn<(t: Task, a: TaskAction, text?: string) => Promise<void>>(() => result);
  const onClose = vi.fn();
  act(() => render(<TaskSheet task={t} onClose={onClose} online={online} onAction={onAction} />, host));
  return { onAction, onClose };
}

describe("TaskSheet", () => {
  it("shows the step log and the result", () => {
    show(task({ state: "done", summary: "Found three.", endedAt: "2026-12-08T10:00:42Z" }));
    expect(host.querySelector("h2")?.textContent).toBe("Find three cafés near the office");
    const steps = [...host.querySelectorAll(".task-steps li")].map((li) => li.textContent);
    expect(steps[0]).toContain("Ran a command");
    expect(steps[0]).toContain("ls -la");
    expect(steps[1]).toContain("Searched the web");
    expect(host.querySelector(".task-summary")?.textContent).toBe("Found three.");
    // Ended work can't be stopped or steered.
    expect(button("Stop")).toBeUndefined();
    expect(host.querySelector("textarea")).toBeNull();
  });

  it("stop asks then sends", async () => {
    const { onAction } = show(task());
    await click(button("Stop"));
    expect(onAction).not.toHaveBeenCalled();
    expect(host.textContent).toContain("Stop this?");
    await click(button("Keep going"));
    expect(host.textContent).not.toContain("Stop this?");
    await click(button("Stop"));
    await click(host.querySelector(".task-confirm .is-danger") ?? undefined);
    expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ id: "t:sa1" }), "stop");
    expect(host.textContent).toContain("Stopping…");
  });

  it("steer sends text", async () => {
    const { onAction } = show(task());
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(button("Send")?.disabled).toBe(true);
    act(() => {
      field.value = "Only ones with wifi, please";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button("Send"));
    expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ id: "t:sa1" }), "steer", "Only ones with wifi, please");
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("");
    expect(host.textContent).toContain("Sent.");
  });

  it("shows a failed steer and keeps the text", async () => {
    show(task(), true, Promise.reject(new Error("It can't take new instructions right now.")));
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      field.value = "hurry";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button("Send"));
    expect(host.querySelector("[role=alert]")?.textContent).toBe("It can't take new instructions right now.");
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("hurry");
  });

  it("keeps a steer in flight sending when a stop starts and settles", async () => {
    let finishSteer!: () => void;
    const steering = new Promise<void>((res) => (finishSteer = res));
    const onAction = vi.fn<(t: Task, a: TaskAction, text?: string) => Promise<void>>((_t, a) =>
      a === "steer" ? steering : Promise.resolve(),
    );
    act(() => render(<TaskSheet task={task()} onClose={vi.fn()} online={true} onAction={onAction} />, host));
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      field.value = "hurry";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button("Send"));
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.disabled).toBe(true);
    await click(button("Stop"));
    await click(host.querySelector(".task-confirm .is-danger") ?? undefined);
    expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ id: "t:sa1" }), "stop");
    // The steer is still out: the field and Send stay disabled, the spinner stays.
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.disabled).toBe(true);
    expect(button("Send")?.disabled).toBe(true);
    expect(host.querySelector(".task-steer .prompt-spinner")).not.toBeNull();
    await act(async () => finishSteer());
    expect(host.querySelector(".task-steer .prompt-spinner")).toBeNull();
  });

  it("hides steer when not allowed", () => {
    show(task({ kind: "process", canSteer: false }));
    expect(host.querySelector("textarea")).toBeNull();
    expect(button("Stop")).toBeDefined();
    show(task({ id: "t:2", canSteer: false, canStop: false }));
    expect(button("Stop")).toBeUndefined();
  });

  it("is disabled offline", () => {
    show(task());
    expect(button("Stop")?.disabled).toBe(false);
    show(task({ id: "t:3" }), false);
    expect(button("Stop")?.disabled).toBe(true);
    expect(host.querySelector("textarea")?.disabled).toBe(true);
    expect(host.textContent).toContain("You're offline");
  });
});
