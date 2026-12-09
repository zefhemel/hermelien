// @vitest-environment happy-dom
// ListModel.sync's grewAtEnd decides whether the list eases to the bottom
// (a reply streaming in, a new message) or snaps (anything else).
import { describe, expect, it } from "vitest";
import type { Message } from "../../protocol";
import { task } from "../testTask";
import { buildTimeline } from "../timeline";
import { ListModel } from "./ListModel";

const msg = (id: string, sec: number, text = id): Message => ({
  id,
  agentId: "a",
  role: "agent",
  text,
  state: "complete",
  createdAt: new Date(Date.UTC(2026, 11, 9, 10, 0, sec)).toISOString(),
});

function after(first: Message[], next: Message[]): boolean {
  const m = new ListModel("a");
  m.sync(buildTimeline(first, []));
  m.sync(buildTimeline(next, []));
  return m.grewAtEnd;
}

describe("ListModel.sync grewAtEnd", () => {
  const a = msg("a", 1), c = msg("c", 3), e = msg("e", 5);

  it("is false for a first load", () => {
    const m = new ListModel("a");
    m.sync(buildTimeline([a, c], []));
    expect(m.grewAtEnd).toBe(false);
  });

  it("is true for a new last message, or the last one changing (a reply streaming in)", () => {
    expect(after([a, c], [a, c, e])).toBe(true);
    expect(after([a, c], [a, { ...c, text: "c and more" }])).toBe(true);
  });

  it("is false when older rows come in between, the last row unchanged (a history page merged at launch)", () => {
    expect(after([a, e], [a, c, e])).toBe(false);
  });

  it("is false for older rows prepended", () => {
    expect(after([c, e], [a, c, e])).toBe(false);
  });

  it("is true for a new card at the end", () => {
    const t = task({ id: "t1", agentId: "a", startedAt: new Date(Date.UTC(2026, 11, 9, 10, 0, 9)).toISOString() });
    expect(new ListModel("a").grewAtEnd).toBe(false);
    const m = new ListModel("a");
    m.sync(buildTimeline([a, c], []));
    m.sync(buildTimeline([a, c], [], [t]));
    expect(m.grewAtEnd).toBe(true);
  });
});
