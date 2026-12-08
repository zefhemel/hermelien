import { describe, expect, it } from "vitest";
import { REVEAL_TAU_MS, SNAP_CHARS, revealStep } from "./reveal";

const FRAME = 1000 / 60;

/** Simulates frames until the reveal catches up; returns the frame count. */
function framesToCatchUp(from: number, text: string): number {
  let shown = from;
  let frames = 0;
  while (shown < text.length && frames < 10_000) {
    shown = revealStep(shown, text, FRAME);
    frames++;
  }
  return frames;
}

describe("revealStep", () => {
  it("always makes progress and never overshoots", () => {
    const text = "hello world";
    let shown = 0;
    let prev = -1;
    while (shown < text.length) {
      expect(shown).toBeGreaterThan(prev);
      prev = shown;
      shown = revealStep(shown, text, FRAME);
      expect(shown).toBeLessThanOrEqual(text.length);
    }
    expect(shown).toBe(text.length);
  });

  it("spreads a burst over several frames instead of one", () => {
    const frames = framesToCatchUp(0, "x".repeat(400));
    expect(frames).toBeGreaterThan(5);
    // …but catches up within about half a second.
    expect(frames * FRAME).toBeLessThan(REVEAL_TAU_MS * 8);
  });

  it("shows a huge backlog at once", () => {
    expect(revealStep(0, "x".repeat(SNAP_CHARS + 1), FRAME)).toBe(SNAP_CHARS + 1);
  });

  it("jumps to the target when the text shrank (a replaced message)", () => {
    expect(revealStep(50, "short", FRAME)).toBe(5);
  });

  it("does not dump text after a long pause (hidden tab)", () => {
    expect(revealStep(0, "x".repeat(1000), 5000)).toBeLessThan(1000);
  });

  it("never splits a surrogate pair", () => {
    const text = "a😀b😀c😀d😀e😀f";
    let shown = 0;
    while (shown < text.length) {
      shown = revealStep(shown, text, 1);
      const c = text.charCodeAt(shown - 1);
      expect(c >= 0xd800 && c <= 0xdbff).toBe(false);
    }
  });
});
