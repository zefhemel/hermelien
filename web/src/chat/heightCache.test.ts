import { afterEach, describe, expect, it, vi } from "vitest";
import { saveHeights, setHeightStore, type HeightKey } from "./heightCache";
import type { Item } from "./timeline";

const row = (id: string): Item => ({
  kind: "message",
  msg: { id, agentId: "default", role: "agent", text: id, state: "complete", createdAt: "2026-12-08T10:00:00Z" },
});

afterEach(() => {
  setHeightStore(null);
  vi.useRealTimers();
});

describe("saveHeights", () => {
  it("saves measured rows by key and leaves out the typing row", async () => {
    vi.useFakeTimers();
    const saved = new Map<HeightKey, Record<string, number>>();
    setHeightStore({ get: async (k) => saved.get(k), set: async (k, v) => void saved.set(k, v) });
    const card: Item = { kind: "prompt", prompt: { id: "p:1", state: "open" } as never };
    const rows: Item[] = [row("a"), row("b"), card, { kind: "typing", agentId: "default" }];
    const heights = new Map([
      ["a", 40.04],
      ["p:1#open", 120],
      ["typing:default", 50],
    ]);
    saveHeights("default", 360, rows, heights);
    await vi.runAllTimersAsync();
    const [rec] = [...saved.values()];
    expect(rec).toEqual({ __width: 360, a: 40, "p:1#open": 120 });
  });
});
