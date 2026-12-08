// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { computeViewportVars, installViewport, keyboardHeight } from "./viewport";

describe("computeViewportVars", () => {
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

class FakeVV extends EventTarget {
  height = 844;
  offsetTop = 0;
}

describe("installViewport", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("sets --vvh and --vv-top in the frame of the resize and tracks the keyboard", async () => {
    const vv = new FakeVV();
    vi.stubGlobal("visualViewport", vv);
    const frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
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
    expect(frames.length).toBe(0);

    off();
    vv.height = 844;
    vv.dispatchEvent(new Event("resize"));
    expect(root.style.getPropertyValue("--vvh")).toBe("400px");
  });
});
