import { describe, expect, it } from "vitest";
import type { Step } from "../protocol";
import { currentStep } from "../model";
import { activitySummary, stepDetail, formatDuration, stepLabel } from "./activity";

const step = (tool: string, state: Step["state"] = "done", id = tool): Step => ({ id, tool, state });

describe("stepLabel", () => {
  it("uses plain phrases for known tools, by state", () => {
    expect(stepLabel(step("terminal", "running"))).toBe("Running a command");
    expect(stepLabel(step("terminal"))).toBe("Ran a command");
    expect(stepLabel(step("web_search", "running"))).toBe("Searching the web");
    expect(stepLabel(step("browser_navigate"))).toBe("Browsed the web");
  });

  it("falls back to the tool's name", () => {
    expect(stepLabel(step("mcp_linear_list_issues", "running"))).toBe("Using linear list issues");
    expect(stepLabel(step("", "failed"))).toBe("Used a tool");
  });
});

describe("activitySummary", () => {
  it("summarizes one step, several steps and failures", () => {
    expect(activitySummary([])).toBe("");
    expect(activitySummary([step("terminal", "failed")])).toBe("Ran a command · 1 failed");
    expect(activitySummary([step("terminal", "done", "a"), step("terminal", "done", "b")])).toBe("Ran 2 commands");
    expect(activitySummary([step("terminal"), step("web_search"), step("memory", "failed")])).toBe(
      "Used 3 tools · 1 failed",
    );
  });
});

describe("currentStep", () => {
  it("shows the newest running step, else the last one until text arrives", () => {
    const steps = [step("web_search", "running", "a"), step("terminal", "done", "b")];
    expect(currentStep(steps, true)?.id).toBe("a");
    const done = [step("web_search", "done", "a"), step("terminal", "done", "b")];
    expect(currentStep(done, false)?.id).toBe("b");
    expect(currentStep(done, true)).toBeUndefined();
    expect(currentStep(undefined, false)).toBeUndefined();
  });
});

describe("formatDuration", () => {
  it("formats short and long durations", () => {
    expect(formatDuration(undefined)).toBe("");
    expect(formatDuration(40)).toBe("");
    expect(formatDuration(1470)).toBe("1.5s");
    expect(formatDuration(12_400)).toBe("12s");
    expect(formatDuration(125_000)).toBe("2m 5s");
  });
});

describe("stepDetail", () => {
  it("shows words for a person (a question, a goal, a plan, a search), never a command, a path or code", () => {
    const d = (tool: string, detail: string) => stepDetail({ id: "x", tool, state: "running", detail });
    expect(d("terminal", "sleep 20; echo done")).toBe("");
    expect(d("process", "date")).toBe("");
    expect(d("read_file", "/etc/hosts")).toBe("");
    expect(d("execute_code", "print(1)")).toBe("");
    expect(d("mcp_linear_list_issues", '{"q":1}')).toBe("");
    expect(d("clarify", "Pick a colour")).toBe("Pick a colour");
    expect(d("delegate_task", "Find flights")).toBe("Find flights");
    expect(d("todo", "Draft replies")).toBe("Draft replies");
    expect(d("web_search", "otters")).toBe("otters");
    expect(stepDetail({ id: "x", tool: "clarify", state: "running" })).toBe("");
  });
});
