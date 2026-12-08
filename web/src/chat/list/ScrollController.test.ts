// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Virtualizer } from "../virtualizer";
import { ScrollController, type ScrollHooks } from "./ScrollController";

const VH = 600;
const N = 100;
const H = 100;
const BOTTOM = N * H - VH;

/** A scroller with only what ScrollController touches: scrollTop, clientHeight, dataset, listeners. */
class FakeScroller extends EventTarget {
  scrollTop = 0;
  clientHeight = VH;
  dataset: Record<string, string> = {};
}

let frames: Map<number, FrameRequestCallback>;
let nextFrame: number;
let clock: number;

/** Runs pending animation frames, one frame (16 ms) at a time. */
function runFrames(max = 200): void {
  for (let i = 0; i < max && frames.size > 0; i++) {
    clock += 16;
    const due = [...frames.values()];
    frames.clear();
    for (const f of due) f(clock);
  }
}

function setup() {
  const v = new Virtualizer({ estimate: () => H, overscanPx: 200 });
  v.setViewport(VH);
  v.setItems(Array.from({ length: N }, (_, i) => `m${i}`));
  const el = new FakeScroller();
  const content = { style: { transform: "" } } as unknown as HTMLElement;
  const away: boolean[] = [];
  const pinned: boolean[] = [];
  const hooks: ScrollHooks = {
    content,
    rendered: () => v.range(),
    rerender: () => {},
    away: (a) => away.push(a),
    pinned: (p) => pinned.push(p),
  };
  const ctl = new ScrollController(el as unknown as HTMLElement, v, hooks);
  ctl.restore("snap");
  return { v, el, content, away, pinned, ctl };
}

/** A user scroll: input, then the scroll event at the new position. */
function userScroll(el: FakeScroller, top: number, input = "wheel") {
  el.dispatchEvent(new Event(input));
  el.scrollTop = top;
  el.dispatchEvent(new Event("scroll"));
}

beforeEach(() => {
  frames = new Map();
  nextFrame = 1;
  clock = 1000;
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.spyOn(performance, "now").mockImplementation(() => clock);
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => {
    frames.set(nextFrame, f);
    return nextFrame++;
  });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("ScrollController", () => {
  it("tells the pinned hook when the list starts and stops following the bottom", () => {
    const { el, pinned, ctl } = setup();
    expect(pinned).toEqual([true]);
    userScroll(el, 2000);
    expect(pinned).toEqual([true, false]);
    clock += 1000;
    ctl.jumpToLatest();
    expect(pinned).toEqual([true, false, true]);
    ctl.dispose();
  });

  it("follows growth at the bottom with an eased scroll", () => {
    const { v, el, ctl } = setup();
    expect(el.scrollTop).toBe(BOTTOM);
    expect(el.dataset.pinned).toBe("1");
    v.setMeasured("m99", H + 300, { grewAtEnd: true });
    ctl.restore("smooth");
    // Not a jump: the first frame moves part of the way.
    expect(el.scrollTop).toBe(BOTTOM);
    runFrames(1);
    expect(el.scrollTop).toBeGreaterThan(BOTTOM);
    expect(el.scrollTop).toBeLessThan(BOTTOM + 300);
    runFrames();
    expect(el.scrollTop).toBe(BOTTOM + 300);
    expect(frames.size).toBe(0);
    ctl.dispose();
  });

  it("stops following on user input", () => {
    const { v, el, ctl } = setup();
    v.setMeasured("m99", H + 300, { grewAtEnd: true });
    ctl.restore("smooth");
    runFrames(1);
    el.dispatchEvent(new Event("wheel"));
    // The follow lands on the target, so the list stays pinned.
    expect(el.scrollTop).toBe(BOTTOM + 300);
    expect(frames.size).toBe(0);
    expect(v.stickToBottom).toBe(true);
    ctl.dispose();
  });

  it("absorbs a correction mid-fling as a deviation and folds it in at rest", () => {
    const { v, el, content, ctl } = setup();
    el.dispatchEvent(new Event("touchstart"));
    userScroll(el, 5000, "touchmove");
    expect(v.stickToBottom).toBe(false);
    const before = el.scrollTop;
    // A row above the viewport grows by 50 px while the finger is down.
    v.setMeasured("m10", H + 50);
    ctl.restore("auto");
    expect(el.scrollTop).toBe(before);
    expect(content.style.transform).toBe("translate3d(0, -50px, 0)");
    el.dispatchEvent(new Event("touchend"));
    clock += 200;
    vi.advanceTimersByTime(200);
    expect(content.style.transform).toBe("");
    expect(el.scrollTop).toBe(before + 50);
    ctl.dispose();
  });

  it("puts a non-user scroll back instead of unpinning", () => {
    const { v, el, ctl } = setup();
    el.scrollTop = 1234; // the browser clamped or re-laid out
    el.dispatchEvent(new Event("scroll"));
    expect(el.scrollTop).toBe(BOTTOM);
    expect(v.stickToBottom).toBe(true);
    ctl.dispose();
  });

  it("reports away on a user scroll, and jumpToLatest pins and eases back", () => {
    const { v, el, away, ctl } = setup();
    userScroll(el, 2000);
    expect(away.at(-1)).toBe(true);
    expect(el.dataset.pinned).toBe("0");
    clock += 1000; // the user's scroll is over
    ctl.jumpToLatest();
    expect(away.at(-1)).toBe(false);
    expect(v.stickToBottom).toBe(true);
    expect(el.dataset.pinned).toBe("1");
    // Far away: jump close, ease the rest.
    expect(el.scrollTop).toBe(BOTTOM - 240);
    runFrames();
    expect(el.scrollTop).toBe(BOTTOM);
    ctl.dispose();
  });

  it("jumpTo puts a row just under the header", () => {
    const { v, el, away, ctl } = setup();
    ctl.jumpTo(50);
    expect(v.stickToBottom).toBe(false);
    // Row 50's top sits 120 px below the list's top.
    expect(el.scrollTop).toBe(50 * H - 120);
    expect(away.at(-1)).toBe(true);
    ctl.dispose();
  });

  it("dispose removes its listeners", () => {
    const { v, el, ctl } = setup();
    ctl.dispose();
    userScroll(el, 2000);
    expect(v.stickToBottom).toBe(true);
  });
});
