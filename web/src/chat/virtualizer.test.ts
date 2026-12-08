import { describe, expect, it } from "vitest";
import { Virtualizer } from "./virtualizer";

const VH = 600;

/** Ids m{from}..m{from + n - 1}. */
const ids = (n: number, from = 0) => Array.from({ length: n }, (_, i) => `m${from + i}`);

/** n items of 100 px each (ids m0..), viewport 600 px, overscan 200 px. Starts at the bottom. */
function make(n = 100, h = 100) {
  const v = new Virtualizer({ estimate: () => h, overscanPx: 200 });
  v.setViewport(VH);
  v.setItems(ids(n));
  return v;
}

/** Screen y of item i's top, relative to the viewport top, after restoring scroll. */
function screenTop(v: Virtualizer, i: number): number {
  return v.offsetOf(i) - v.scrollTopToRestore();
}

/** Screen y of the item with this id's top. */
const screenTopOf = (v: Virtualizer, id: string) => screenTop(v, v.indexOf(id));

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
    v.setMeasured("m3", 250);
    expect(v.totalHeight()).toBe(1150);
    expect(v.offsetOf(4)).toBe(550);
  });

  it("keeps anchor when item above viewport grows", () => {
    const v = make();
    v.onScroll(5000);
    expect(v.isAtBottom()).toBe(false);
    const a = v.anchor();
    const before = screenTopOf(v, a.id);
    v.setMeasured("m10", 300); // +200, well above the viewport
    expect(v.anchor().id).toBe(a.id);
    expect(screenTopOf(v, a.id)).toBe(before);
    expect(v.scrollTopToRestore()).toBe(5200);
    // The range follows the restored position.
    expect(v.range().start).toBe(48);
  });

  it("keeps anchor on prepend of 50 items", () => {
    const v = make();
    v.onScroll(3000);
    const a = v.anchor();
    const i = v.indexOf(a.id);
    const before = screenTopOf(v, a.id);
    v.setItems([...ids(50, -50), ...ids(100)]);
    expect(v.anchor()).toEqual(a);
    expect(v.indexOf(a.id)).toBe(i + 50);
    expect(screenTopOf(v, a.id)).toBe(before);
    expect(v.scrollTopToRestore()).toBe(3000 + 50 * 100);
    // Measured heights move with their items.
    const w = make(10, 100);
    w.setMeasured("m9", 400);
    w.setItems([...ids(2, -2), ...ids(10)]);
    expect(w.offsetOf(11)).toBe(1100);
    expect(w.totalHeight()).toBe(1500);
  });

  it("keeps the anchor's on-screen offset when 50 measured ids are prepended above it (Review Focus #4)", () => {
    const v = make();
    v.setMeasured("m30", 340);
    v.setMeasured("m55", 180);
    v.onScroll(4321);
    const a = v.anchor();
    const before = screenTopOf(v, a.id);
    const older = ids(50, -50);
    v.batch(() => {
      v.setItems([...older, ...ids(100)]);
      // Heights of the older rows arrive with them (the height cache).
      older.forEach((id, k) => v.setMeasured(id, 60 + k));
    });
    expect(v.anchor()).toEqual(a);
    expect(screenTopOf(v, a.id)).toBe(before);
    expect(v.isAtBottom()).toBe(false);
    // And again once they are measured one by one, outside a batch.
    v.setMeasured("m-10", 500);
    expect(screenTopOf(v, a.id)).toBe(before);
  });

  it("follows the anchor's id when rows are inserted above it or removed", () => {
    const v = make();
    v.onScroll(5000);
    const a = v.anchor();
    const before = screenTopOf(v, a.id);
    // A card inserted mid-list, above the anchor.
    const list = ids(100);
    list.splice(20, 0, "card");
    v.setItems(list);
    expect(v.anchor()).toEqual(a);
    expect(screenTopOf(v, a.id)).toBe(before);
    // Measurements are kept by id: a row that leaves and returns keeps its height.
    v.setMeasured("card", 250);
    v.setItems(ids(100));
    expect(v.heights().get("card")).toBe(250);
    v.setItems(list);
    expect(v.heightOf(20)).toBe(250);
    expect(v.isMeasured(20)).toBe(true);
  });

  it("falls back to the row at the anchor's old index when its id goes away", () => {
    const v = make();
    v.onScroll(5030);
    const a = v.anchor();
    const i = v.indexOf(a.id);
    // The anchored row's id changes in place (a prompt's state, an optimistic copy).
    const list = ids(100);
    list[i] = "replaced";
    v.setItems(list);
    expect(v.anchor()).toEqual({ id: "replaced", offset: a.offset });
    // Past the end: the last row's bottom edge.
    const w = make(10);
    w.onScroll(100);
    expect(w.anchor()).toEqual({ id: "m7", offset: 100 });
    w.setItems(ids(5));
    expect(w.anchor()).toEqual({ id: "m4", offset: 0 });
  });

  it("sticks to bottom when last item grows while at bottom", () => {
    const v = make();
    v.onScroll(10_000 - VH - 10); // within threshold
    expect(v.isAtBottom()).toBe(true);
    v.setMeasured("m99", 900);
    expect(v.scrollTopToRestore()).toBe(v.totalHeight() - VH);
    expect(v.isAtBottom()).toBe(true);
    // A new message at the end also stays pinned.
    v.setItems(ids(101));
    expect(v.scrollTopToRestore()).toBe(v.totalHeight() - VH);
  });

  it("does not stick when user scrolled up", () => {
    const v = make();
    v.onScroll(10_000 - VH - 300);
    expect(v.isAtBottom()).toBe(false);
    const st = v.scrollTopToRestore();
    v.setMeasured("m99", 900);
    v.setItems(ids(101));
    expect(v.scrollTopToRestore()).toBe(st);
    expect(v.isAtBottom()).toBe(false);
  });

  it("keeps the anchor's top in place when it grows at its end (a streaming reply, S11)", () => {
    const v = make();
    v.setMeasured("m99", 2000); // a long reply streaming in at the bottom
    // Scrolled up so the viewport bottom sits inside the reply.
    v.onScroll(v.offsetOf(99) + 300 - VH);
    expect(v.stickToBottom).toBe(false);
    expect(v.anchor().id).toBe("m99");
    const before = screenTop(v, 99);
    v.setMeasured("m99", 2400, { grewAtEnd: true });
    expect(screenTop(v, 99)).toBe(before);
    // Without the hint, a re-measure keeps the bottom edge (a re-wrap).
    v.setMeasured("m99", 2000);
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
    expect(v.offsetOf(v.indexOf(a.id)) + 100 - bottom).toBe(a.offset);
  });

  it("re-anchors on the row crossing the bottom once the anchor shrank out of view (S21)", () => {
    const v = make(100, 400);
    // Item 50 spans 20000..20400; only its top 20 px show.
    v.onScroll(20_020 - VH);
    expect(v.anchor()).toEqual({ id: "m50", offset: 380 });
    // A rotation re-wraps it to 100 px: kept 380 px below the bottom, it is
    // out of view, and the row the user sees there is item 49.
    v.setMeasured("m50", 100);
    const st = v.scrollTopToRestore();
    v.keepAnchorInView();
    expect(v.scrollTopToRestore()).toBe(st);
    const a = v.anchor();
    expect(a.id).toBe("m49");
    expect(v.offsetOf(49) + v.heightOf(49) - (st + VH)).toBe(a.offset);
    // Rotating back (item 50 is tall again) keeps item 49 where it was.
    v.setMeasured("m50", 400);
    expect(v.offsetOf(49) + v.heightOf(49) - (v.scrollTopToRestore() + VH)).toBe(a.offset);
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
    v.setItems([]);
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
    a.setMeasured("m10", 300);
    a.setMeasured("m20", 50);
    a.clearMeasured("m20");
    b.batch(() => {
      b.setMeasured("m10", 300);
      b.setMeasured("m20", 50);
      b.clearMeasured("m20");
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
    v.setAnchor(saved.id, saved.offset);
    expect(v.isAtBottom()).toBe(false);
    expect(v.scrollTopToRestore()).toBe(5030);
    expect(v.anchor()).toEqual(saved);

    // Heights measured after the restore keep the anchor where it was.
    v.setMeasured("m10", 300);
    expect(screenTop(v, 56)).toBe(screenTop(before, 56));

    // Not in the list: ignored.
    v.setAnchor("m500", 0);
    expect(v.anchor().id).toBe("m56");
  });
});
