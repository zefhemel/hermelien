import { describe, expect, it } from "vitest";
import { chatKey, currentStep, isHiddenMessage, isLiveTask, isWaitingMessage, stateClass } from "./model";
import { timeOf } from "./time";
import type { Message, Step } from "./protocol";

const step = (id: string, state: Step["state"]): Step => ({ id, tool: "terminal", state });
const msg = (role: Message["role"], state: Message["state"]) => ({ role, state });

describe("model", () => {
  it("counts running and needs-you tasks as live", () => {
    expect(isLiveTask({ state: "running" })).toBe(true);
    expect(isLiveTask({ state: "needs_you" })).toBe(true);
    expect(isLiveTask({ state: "done" })).toBe(false);
    expect(isLiveTask({ state: "failed" })).toBe(false);
    expect(isLiveTask({ state: "cancelled" })).toBe(false);
  });

  it("picks a task's step: running, else the next to do, else the last", () => {
    expect(currentStep([step("a", "done"), step("b", "running"), step("c", "pending")], false, true)?.id).toBe("b");
    expect(currentStep([step("a", "done"), step("b", "pending"), step("c", "pending")], false, true)?.id).toBe("b");
    expect(currentStep([step("a", "done"), step("b", "done")], false, true)?.id).toBe("b");
    expect(currentStep([], false, true)).toBeUndefined();
    expect(currentStep(undefined, false, true)).toBeUndefined();
  });

  it("hides waiting and cancelled messages; only the user's wait in the tray", () => {
    expect(isHiddenMessage(msg("user", "queued"))).toBe(true);
    expect(isHiddenMessage(msg("user", "steering"))).toBe(true);
    expect(isHiddenMessage(msg("user", "cancelled"))).toBe(true);
    expect(isHiddenMessage(msg("user", "complete"))).toBe(false);
    expect(isHiddenMessage(msg("agent", "silent"))).toBe(true);
    expect(isWaitingMessage(msg("user", "queued"))).toBe(true);
    expect(isWaitingMessage(msg("user", "steering"))).toBe(true);
    expect(isWaitingMessage(msg("user", "cancelled"))).toBe(false);
    expect(isWaitingMessage(msg("agent", "queued"))).toBe(false);
  });

  it("makes a state a class and a time ms", () => {
    expect(stateClass("needs_you")).toBe("is-needs-you");
    expect(stateClass("answered_elsewhere")).toBe("is-answered-elsewhere");
    expect(timeOf("2026-12-08T10:00:00.000Z")).toBe(Date.UTC(2026, 11, 8, 10));
    expect(timeOf(undefined)).toBe(0);
  });

  it("keys the Bot Chat by agent and any other chat by agent and session", () => {
    expect(chatKey("a")).toBe("a");
    expect(chatKey("a", undefined)).toBe("a");
    expect(chatKey("a", "")).toBe("a");
    expect(chatKey("a", "s")).toBe("a/s");
  });
});
