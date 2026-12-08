import { describe, expect, it } from "vitest";
import { Virtualizer } from "./virtualizer";

const VH = 600;

/** n items of 100 px each, viewport 600 px, overscan 200 px. Starts at the bottom. */
function make(n = 100, h = 100) {
  const v = new Virtualizer({ estimate: () => h, overscanPx: 200 });
  v.setViewport(VH);
  v.setCount(n);
  return v;
}

/** Screen y of item i's top, relative to the viewport top, after restoring scroll. */
function screenTop(v: Virtualizer, i: number): number {
  return v.offsetOf(i) - v.scrollTopToRestore();
}

describe("Virtualizer", () => {
  it("starts at the bottom", () => {
    const v = make();
    expect(v.totalHeight()).toBe(10_000);
    expect(v.scrollTopToRestore()).toBe(10_000 - VH);
    expect(v.isAtBottom()).toBe(true);
  });

  it("range covers viewport plus overscan", () => {
    const v = make();
    v.onScroll(5000); // viewport 5000..5600, with overscan 4800..5800
    const r = v.range();
    expect(r.start).toBe(48);
    expect(r.end).toBe(58);
    expect(r.padTop).toBe(4800);
    expect(r.padBottom).toBe(10_000 - 5800);
    expect(r.padTop + (r.end - r.start) * 100 + r.padBottom).toBe(v.totalHeight());

    // Partially visible items count; range clamps at the ends.
    v.onScroll(50);
    const top = v.range();
    expect(top.start).toBe(0);
    expect(top.end).toBe(9); // covers 0..850
    expect(top.padTop).toBe(0);
  });

  it("uses measured heights over estimates", () => {
    const v = make(10, 100);
    v.setMeasured(3, 250);
    expect(v.totalHeight()).toBe(1150);
    expect(v.offsetOf(4)).toBe(550);
  });

  it("keeps anchor when item above viewport grows", () => {
    const v = make();
    v.onScroll(5000);
    expect(v.isAtBottom()).toBe(false);
    const a = v.anchor();
    const before = screenTop(v, a.index);
    v.setMeasured(10, 300); // +200, well above the viewport
    expect(v.anchor().index).toBe(a.index);
    expect(screenTop(v, a.index)).toBe(before);
    expect(v.scrollTopToRestore()).toBe(5200);
    // The range follows the restored position.
    expect(v.range().start).toBe(48);
  });

  it("keeps anchor on prepend of 50 items", () => {
    const v = make();
    v.onScroll(3000);
    const a = v.anchor();
    const before = screenTop(v, a.index);
    v.setCount(150, { prepended: 50 });
    expect(v.anchor().index).toBe(a.index + 50);
    expect(screenTop(v, a.index + 50)).toBe(before);
    expect(v.scrollTopToRestore()).toBe(3000 + 50 * 100);
    // Measured heights move with their items.
    const w = make(10, 100);
    w.setMeasured(9, 400);
    w.setCount(12, { prepended: 2 });
    expect(w.offsetOf(11)).toBe(1100);
    expect(w.totalHeight()).toBe(1500);
  });

  it("sticks to bottom when last item grows while at bottom", () => {
    const v = make();
    v.onScroll(10_000 - VH - 10); // within threshold
    expect(v.isAtBottom()).toBe(true);
    v.setMeasured(99, 900);
    expect(v.scrollTopToRestore()).toBe(v.totalHeight() - VH);
    expect(v.isAtBottom()).toBe(true);
    // A new message at the end also stays pinned.
    v.setCount(101);
    expect(v.scrollTopToRestore()).toBe(v.totalHeight() - VH);
  });

  it("does not stick when user scrolled up", () => {
    const v = make();
    v.onScroll(10_000 - VH - 300);
    expect(v.isAtBottom()).toBe(false);
    const st = v.scrollTopToRestore();
    v.setMeasured(99, 900);
    v.setCount(101);
    expect(v.scrollTopToRestore()).toBe(st);
    expect(v.isAtBottom()).toBe(false);
  });

  it("keeps the anchor's top in place when it grows at its end (a streaming reply, S11)", () => {
    const v = make();
    v.setMeasured(99, 2000); // a long reply streaming in at the bottom
    // Scrolled up so the viewport bottom sits inside the reply.
    v.onScroll(v.offsetOf(99) + 300 - VH);
    expect(v.stickToBottom).toBe(false);
    expect(v.anchor().index).toBe(99);
    const before = screenTop(v, 99);
    v.setMeasured(99, 2400, { grewAtEnd: true });
    expect(screenTop(v, 99)).toBe(before);
    // Without the hint, a re-measure keeps the bottom edge (a re-wrap).
    v.setMeasured(99, 2000);
    expect(screenTop(v, 99)).toBe(before + 400);
  });

  it("viewport shrink at bottom keeps last item bottom-aligned", () => {
    const v = make();
    v.setViewport(300); // keyboard opens
    expect(v.scrollTopToRestore()).toBe(10_000 - 300);
    expect(v.offsetOf(99) + 100 - v.scrollTopToRestore()).toBe(300);
    v.setViewport(VH); // keyboard closes
    expect(v.scrollTopToRestore()).toBe(10_000 - VH);
  });

  it("viewport shrink mid-list keeps the anchor's distance from the bottom", () => {
    const v = make();
    v.onScroll(5000);
    const a = v.anchor();
    v.setViewport(300);
    const bottom = v.scrollTopToRestore() + 300;
    expect(v.offsetOf(a.index) + 100 - bottom).toBe(a.offsetFromViewportBottom);
  });

  it("re-anchors on the row crossing the bottom once the anchor shrank out of view (S21)", () => {
    const v = make(100, 400);
    // Item 50 spans 20000..20400; only its top 20 px show.
    v.onScroll(20_020 - VH);
    expect(v.anchor()).toEqual({ index: 50, offsetFromViewportBottom: 380 });
    // A rotation re-wraps it to 100 px: kept 380 px below the bottom, it is
    // out of view, and the row the user sees there is item 49.
    v.setMeasured(50, 100);
    const st = v.scrollTopToRestore();
    v.keepAnchorInView();
    expect(v.scrollTopToRestore()).toBe(st);
    const a = v.anchor();
    expect(a.index).toBe(49);
    expect(v.offsetOf(49) + v.heightOf(49) - (st + VH)).toBe(a.offsetFromViewportBottom);
    // Rotating back (item 50 is tall again) keeps item 49 where it was.
    v.setMeasured(50, 400);
    expect(v.offsetOf(49) + v.heightOf(49) - (v.scrollTopToRestore() + VH)).toBe(a.offsetFromViewportBottom);
  });

  it("keeps an anchor that still crosses the bottom", () => {
    const v = make();
    v.onScroll(5000);
    const a = v.anchor();
    v.keepAnchorInView();
    expect(v.anchor()).toEqual(a);
  });

  it("handles content shorter than the viewport and empty lists", () => {
    const v = make(3, 100);
    expect(v.scrollTopToRestore()).toBe(0);
    expect(v.isAtBottom()).toBe(true);
    expect(v.range()).toEqual({ start: 0, end: 3, padTop: 0, padBottom: 0 });
    v.setCount(0);
    expect(v.range()).toEqual({ start: 0, end: 0, padTop: 0, padBottom: 0 });
    expect(v.scrollTopToRestore()).toBe(0);
  });
});

describe("Virtualizer.batch", () => {
  it("re-anchors once with the same result as individual updates", () => {
    const a = make();
    const b = make();
    a.onScroll(5000);
    b.onScroll(5000);
    a.setMeasured(10, 300);
    a.setMeasured(20, 50);
    a.clearMeasured(20);
    b.batch(() => {
      b.setMeasured(10, 300);
      b.setMeasured(20, 50);
      b.clearMeasured(20);
    });
    expect(b.scrollTopToRestore()).toBe(a.scrollTopToRestore());
    expect(b.range()).toEqual(a.range());
    expect(b.scrollTopToRestore()).toBe(5200);
  });

  it("restores a saved anchor (after an update reload)", () => {
    const before = make();
    before.onScroll(5030);
    const saved = before.anchor(); // item 56, 70 px below the viewport bottom

    const v = make();
    v.setAnchor(saved.index, saved.offsetFromViewportBottom);
    expect(v.isAtBottom()).toBe(false);
    expect(v.scrollTopToRestore()).toBe(5030);
    expect(v.anchor()).toEqual(saved);

    // Heights measured after the restore keep the anchor where it was.
    v.setMeasured(10, 300);
    expect(screenTop(v, 56)).toBe(screenTop(before, 56));

    // Out of range: ignored.
    v.setAnchor(500, 0);
    expect(v.anchor().index).toBe(56);
  });
});
