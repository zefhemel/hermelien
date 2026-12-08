import { describe, expect, it } from "vitest";
import { IDLE_MS, shouldApply, type ApplyInputs } from "./policy";

const calm: ApplyInputs = { fresh: false, composerFocused: false, composerText: false, streaming: false, idleMs: IDLE_MS };

describe("shouldApply", () => {
  it.each<[string, Partial<ApplyInputs>, boolean]>([
    ["idle, empty unfocused composer, nothing streaming", {}, true],
    ["idle for longer", { idleMs: 60_000 }, true],
    ["the user acted under 2 s ago", { idleMs: IDLE_MS - 1 }, false],
    ["the composer has focus (keyboard up)", { composerFocused: true }, false],
    ["the composer holds a draft", { composerText: true }, false],
    ["a reply is streaming", { streaming: true }, false],
    ["fresh launch or resume", { fresh: true }, true],
    ["fresh, even while focused with a draft", { fresh: true, composerFocused: true, composerText: true }, true],
    ["fresh, even right after a scroll into place", { fresh: true, idleMs: 0 }, true],
    ["fresh, even while streaming", { fresh: true, streaming: true }, true],
  ])("%s", (_, change, want) => {
    expect(shouldApply({ ...calm, ...change })).toBe(want);
  });
});
