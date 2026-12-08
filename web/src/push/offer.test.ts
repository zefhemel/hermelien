import { describe, expect, it } from "vitest";
import type { Prompt, Task } from "../protocol";
import { isMoment, momentIds, shouldOffer } from "./offer";

const prompt = (id: string, kind: Prompt["kind"], state: Prompt["state"] = "open") =>
  ({ id, agentId: "a", kind, state }) as Prompt;
const task = (id: string, kind: Task["kind"], state: Task["state"] = "running") => ({ id, agentId: "a", kind, state }) as Task;

describe("momentIds", () => {
  it("takes open approvals and questions and live subagents and processes", () => {
    const ids = momentIds(
      [prompt("p1", "approval"), prompt("p2", "question"), prompt("p3", "on_computer"), prompt("p4", "approval", "answered")],
      [task("t1", "subagent"), task("t2", "process", "needs_you"), task("t3", "turn"), task("t4", "subagent", "done")],
    );
    expect([...ids].sort()).toEqual(["p1", "p2", "t1", "t2"]);
  });
});

describe("isMoment", () => {
  it("is false for the same ids", () => {
    expect(isMoment(new Set(["a", "b"]), new Set(["a", "b"]))).toBe(false);
  });
  it("is true for a new id", () => {
    expect(isMoment(new Set(["a"]), new Set(["a", "t9"]))).toBe(true);
  });
  it("is false when an id disappeared", () => {
    expect(isMoment(new Set(["a", "b"]), new Set(["a"]))).toBe(false);
  });
});

describe("shouldOffer", () => {
  const good = { support: "default", dismissed: false, moment: true, visible: true, serverOn: true } as const;
  it("offers when everything is right", () => {
    expect(shouldOffer(good)).toBe(true);
  });
  it.each([
    ["granted", { support: "granted" }],
    ["denied", { support: "denied" }],
    ["needs-install", { support: "needs-install" }],
    ["unsupported", { support: "unsupported" }],
    ["dismissed", { dismissed: true }],
    ["no moment", { moment: false }],
    ["hidden", { visible: false }],
    ["server off", { serverOn: false }],
  ] as const)("doesn't offer when %s", (_, flip) => {
    expect(shouldOffer({ ...good, ...flip })).toBe(false);
  });
});
