import { describe, expect, it, vi } from "vitest";
import { richRenderer } from "./refs";
import { sessionTitles, titleKey } from "./sessionTitles";

vi.mock("../api", () => ({ apiFetch: vi.fn(() => new Promise(() => {})) }));

function setTitle(agentId: string, ref: string, title: string) {
  const next = new Map(sessionTitles.peek());
  next.set(titleKey(agentId, ref), title);
  sessionTitles.value = next;
}

describe("richRenderer", () => {
  it("changes only for the chat whose rendered text used the arriving title", () => {
    const a = richRenderer("alpha");
    const b = richRenderer("beta");
    expect(a("see @session:aaaaaaaa")).toContain("Session · aaaaaa");
    expect(b("see @session:bbbbbbbb and @file:/x")).toContain("Session · bbbbbb");

    // A title for a ref no rendered text used: nothing changes.
    setTitle("alpha", "zzzzzzzz", "Unused");
    expect(richRenderer("alpha")).toBe(a);
    expect(richRenderer("beta")).toBe(b);

    // alpha's title arrives: alpha's renderer changes, beta's does not.
    setTitle("alpha", "aaaaaaaa", "Garden plans");
    const a2 = richRenderer("alpha");
    expect(a2).not.toBe(a);
    expect(richRenderer("beta")).toBe(b);
    expect(a2("see @session:aaaaaaaa")).toContain("Garden plans");
  });
});
