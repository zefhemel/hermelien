// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { computeViewportVars, installViewport, keyboardHeight, nextViewport } from "./viewport";

describe("computeViewportVars", () => {
  it("never reports a negative viewport height (S12: iPhone landscape with the keyboard reports -32)", () => {
    const v = computeViewportVars({ height: -32, offsetTop: 0 }, 292);
    expect(v.vvh).toBe(0);
    expect(v.keyboard).toBe(292);
  });
  it("keeps a fractional pan offset (S8: iOS pans 14.66 px; rounding to 15 left the composer 0.34 px off)", () => {
    const v = computeViewportVars({ height: 324.33, offsetTop: 14.66 }, 714);
    expect(v.top).toBe(14.66);
    expect(v.vvh).toBe(324.33);
  });
  it("computeViewportVars reports keyboard height", () => {
    expect(computeViewportVars({ height: 400, offsetTop: 0 }, 844)).toEqual({
      vvh: 400,
      top: 0,
      keyboard: 444,
    });
  });

  it("reports no keyboard when the visual viewport fills the layout viewport", () => {
    expect(computeViewportVars({ height: 844, offsetTop: 0 }, 844).keyboard).toBe(0);
  });

  it("keeps the pan offset and never reports a negative keyboard", () => {
    const v = computeViewportVars({ height: 900, offsetTop: 120 }, 844);
    expect(v.top).toBe(120);
    expect(v.keyboard).toBe(0);
  });
});

describe("nextViewport", () => {
  const base = { vvH: 812, vvTop: 0, scale: 1, layoutH: 812, innerW: 375, focused: false, resumed: false };

  it("follows the visual viewport and tracks the full height while nothing is focused", () => {
    const r = nextViewport({ fullW: 375, fullH: 700 }, base);
    expect(r).toEqual({ state: { keyboard: 0, stale: false, vvh: 812, top: 0 }, fullW: 375, fullH: 812 });
  });

  it("ignores a keyboard-sized viewport on resume while nothing editable is focused (S7)", () => {
    const r = nextViewport({ fullW: 375, fullH: 812 }, { ...base, vvH: 392, resumed: true });
    expect(r.state).toEqual({ keyboard: 0, stale: true, vvh: 812, top: 0 });
  });

  it("is not stale on resume once something is focused, or while pinch-zoomed (S7)", () => {
    const focused = nextViewport({ fullW: 375, fullH: 812 }, { ...base, vvH: 416, resumed: true, focused: true });
    expect(focused.state).toEqual({ keyboard: 396, stale: false, vvh: 416, top: 0 });
    const zoomed = nextViewport({ fullW: 375, fullH: 812 }, { ...base, vvH: 392, resumed: true, scale: 2 });
    expect(zoomed.state.stale).toBe(false);
    expect(zoomed.state.vvh).toBe(392);
  });

  it("measures the keyboard against the full height when the layout viewport shrinks with it (resizes-content)", () => {
    const prev = nextViewport({ fullW: 375, fullH: 0 }, base);
    const r = nextViewport(prev, { ...base, vvH: 420, layoutH: 420, focused: true });
    expect(r.state).toEqual({ keyboard: 392, stale: false, vvh: 420, top: 0 });
    // The full height is the largest seen while focused at this width.
    expect([r.fullW, r.fullH]).toEqual([375, 812]);
  });

  it("re-takes the full height when the width changes, even while focused (rotation)", () => {
    const r = nextViewport({ fullW: 375, fullH: 812 }, { ...base, vvH: 300, layoutH: 375, innerW: 812, focused: true });
    expect([r.fullW, r.fullH]).toEqual([812, 375]);
    expect(r.state.keyboard).toBe(75);
  });

  it("clamps a negative height in landscape with the keyboard (S12)", () => {
    const r = nextViewport({ fullW: 812, fullH: 292 }, { ...base, vvH: -32, layoutH: 292, innerW: 812, focused: true });
    expect(r.state).toEqual({ keyboard: 292, stale: false, vvh: 0, top: 0 });
  });

  it("keeps a fractional pan offset (S8)", () => {
    const r = nextViewport({ fullW: 375, fullH: 714 }, { ...base, vvH: 324.33, vvTop: 14.66, layoutH: 714, focused: true });
    expect(r.state.top).toBe(14.66);
    expect(r.state.vvh).toBe(324.33);
  });
});

class FakeVV extends EventTarget {
  height = 844;
  offsetTop = 0;
}

describe("installViewport", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("marks the root cramped when the visible area has no room for the header (S12: landscape with the keyboard)", () => {
    const vv = new FakeVV();
    vi.stubGlobal("visualViewport", vv);
    vi.stubGlobal("requestAnimationFrame", () => 0);
    vi.stubGlobal("cancelAnimationFrame", () => {});
    Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, value: 402 });
    vv.height = 402;
    const root = document.createElement("div");
    const off = installViewport(root);
    expect(root.dataset.cramped).toBeUndefined();
    vv.height = 120;
    vv.dispatchEvent(new Event("resize"));
    expect(root.dataset.cramped).toBe("1");
    vv.height = 402;
    vv.dispatchEvent(new Event("resize"));
    expect(root.dataset.cramped).toBeUndefined();
    off();
  });

  it("sets --vvh and --vv-top in the frame of the resize and tracks the keyboard", async () => {
    const vv = new FakeVV();
    vi.stubGlobal("visualViewport", vv);
    const frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
    vi.stubGlobal("cancelAnimationFrame", () => {});
    Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, value: 844 });

    const root = document.createElement("div");
    const off = installViewport(root);
    expect(root.style.getPropertyValue("--vvh")).toBe("844px");

    // visualViewport resize/scroll fire in the rendering steps, before this
    // frame's rAF callbacks and paint: apply right away, or the frame paints
    // the composer under the keyboard (or above a phantom gap).
    vv.height = 400;
    vv.offsetTop = 30;
    vv.dispatchEvent(new Event("resize"));
    vv.dispatchEvent(new Event("scroll"));
    expect(root.style.getPropertyValue("--vvh")).toBe("400px");
    expect(root.style.getPropertyValue("--vv-top")).toBe("30px");
    expect(root.dataset.kb).toBe("open");
    expect(keyboardHeight()).toBe(444);

    off();
    vv.height = 844;
    vv.dispatchEvent(new Event("resize"));
    expect(root.style.getPropertyValue("--vvh")).toBe("400px");
  });

  it("sees the keyboard when the layout viewport shrinks with it (resizes-content on a real iPhone)", () => {
    const vv = new FakeVV();
    vi.stubGlobal("visualViewport", vv);
    vi.stubGlobal("requestAnimationFrame", () => 0);
    vi.stubGlobal("cancelAnimationFrame", () => {});
    let layout = 812;
    Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, get: () => layout });
    vv.height = 812;

    const root = document.createElement("div");
    document.body.appendChild(root);
    const field = document.createElement("textarea");
    root.appendChild(field);
    const off = installViewport(root);
    expect(root.dataset.kb).toBeUndefined();

    field.focus();
    layout = 420; // the layout viewport shrinks along with the visual one
    vv.height = 420;
    vv.dispatchEvent(new Event("resize"));
    expect(root.style.getPropertyValue("--vvh")).toBe("420px");
    expect(root.dataset.kb).toBe("open");
    expect(keyboardHeight()).toBe(392);

    field.blur();
    layout = 812;
    vv.height = 812;
    vv.dispatchEvent(new Event("resize"));
    expect(root.dataset.kb).toBeUndefined();

    // Focused with a hardware keyboard: nothing shrinks, no keyboard.
    field.focus();
    vv.dispatchEvent(new Event("resize"));
    expect(root.dataset.kb).toBeUndefined();
    off();
    root.remove();
  });

  it("catches a keyboard close before visualViewport fires resize (S4)", () => {
    // iOS updates visualViewport.height a frame before its resize event when
    // the keyboard is dismissed by a swipe: without a per-frame check, one
    // frame paints the composer 330 px above a phantom gap.
    const vv = new FakeVV();
    vi.stubGlobal("visualViewport", vv);
    let frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
    vi.stubGlobal("cancelAnimationFrame", () => {});
    const runFrame = () => {
      const fs = frames;
      frames = [];
      for (const f of fs) f(performance.now());
    };
    Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, value: 714 });

    const root = document.createElement("div");
    document.body.appendChild(root);
    const field = document.createElement("textarea");
    root.appendChild(field);
    const off = installViewport(root);

    field.focus();
    vv.height = 384;
    vv.dispatchEvent(new Event("resize"));
    expect(root.dataset.kb).toBe("open");

    field.blur();
    runFrame();
    vv.height = 714; // no resize event yet
    runFrame();
    expect(root.style.getPropertyValue("--vvh")).toBe("714px");
    expect(root.dataset.kb).toBeUndefined();

    // Settled: the per-frame check stops.
    for (let i = 0; i < 120; i++) runFrame();
    expect(frames.length).toBe(0);
    off();
    root.remove();
  });
  describe("resume (S7: iOS 27 standalone keeps the keyboard-open viewport after the keyboard closed in the background)", () => {
    function setVisibility(state: "hidden" | "visible") {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
      document.dispatchEvent(new Event("visibilitychange"));
    }

    afterEach(() => {
      delete (document as { visibilityState?: string }).visibilityState;
    });

    function setup() {
      const vv = new FakeVV();
      vi.stubGlobal("visualViewport", vv);
      vi.stubGlobal("requestAnimationFrame", () => 1);
      vi.stubGlobal("cancelAnimationFrame", () => {});
      Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, value: 812 });
      const root = document.createElement("div");
      document.body.appendChild(root);
      const field = document.createElement("textarea");
      root.appendChild(field);
      const off = installViewport(root);
      return { vv, root, field, off };
    }

    it("ignores a keyboard-sized viewport on resume while nothing editable is focused", () => {
      const { vv, root, field, off } = setup();
      field.focus();
      vv.height = 416;
      vv.dispatchEvent(new Event("resize"));
      expect(root.dataset.kb).toBe("open");

      setVisibility("hidden");
      field.blur(); // the keyboard is closed while the app is in the background
      setVisibility("visible");
      vv.height = 392; // stale: no keyboard is drawn
      vv.dispatchEvent(new Event("resize"));
      expect(root.style.getPropertyValue("--vvh")).toBe("812px");
      expect(root.dataset.kb).toBeUndefined();
      expect(keyboardHeight()).toBe(0);

      // Tapping the composer brings the real keyboard back.
      field.focus();
      vv.height = 416;
      vv.dispatchEvent(new Event("resize"));
      expect(root.style.getPropertyValue("--vvh")).toBe("416px");
      expect(root.dataset.kb).toBe("open");
      off();
      root.remove();
    });

    it("still follows the keyboard on resume when the field kept focus (desktop, hardware keyboard)", () => {
      const { vv, root, field, off } = setup();
      field.focus();
      setVisibility("hidden");
      setVisibility("visible");
      vv.height = 416;
      vv.dispatchEvent(new Event("resize"));
      expect(root.style.getPropertyValue("--vvh")).toBe("416px");
      off();
      root.remove();
    });
  });
});
