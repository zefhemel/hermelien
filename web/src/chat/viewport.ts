// Keyboard and visual-viewport handling.
//
// The app root is `position: fixed`, sized to the visual viewport
// (`--vvh`) and shifted by its pan offset (`--vv-top`), so when iOS pans the
// layout viewport to reveal a focused field, the root follows the visible
// area instead of sliding under the keyboard. The document itself never
// scrolls; any pan that does happen is undone.
//
// In Chromium with the VirtualKeyboard API the keyboard overlays the content
// instead, and the composer is lifted with `env(keyboard-inset-height)` (see
// the `.vk` rules in index.html).

/** Frames without a visualViewport change before the per-frame check stops. */
const SETTLE_FRAMES = 30;

/**
 * Below this visible height the floating header would sit on the composer
 * (iPhone landscape with the keyboard open, S12): the root is marked
 * `data-cramped` and the header steps aside.
 */
export const CRAMPED_PX = 240;

/** Below this height the "keyboard" is a toolbar or rounding noise. */
export const KEYBOARD_MIN_PX = 40;

export interface ViewportVars {
  vvh: number;
  top: number;
  keyboard: number;
}

/** Pure: the CSS vars and keyboard height for a visual viewport inside a layout viewport. */
export function computeViewportVars(
  vv: { height: number; offsetTop: number },
  layoutHeight: number,
): ViewportVars {
  // iOS reports a negative height when the keyboard and its accessory bar
  // are taller than the layout viewport (iPhone landscape); a negative
  // --vvh is invalid CSS and the root grew to its whole content height.
  const height = Math.max(0, vv.height);
  // Not rounded to whole px: the root must land exactly on the visible area
  // (iOS pans by fractions of a px, e.g. 14.66 when the emoji keyboard opens).
  return {
    vvh: round2(height),
    top: Math.max(0, round2(vv.offsetTop)),
    keyboard: Math.max(0, Math.round(layoutHeight - height)),
  };
}

const round2 = (x: number) => Math.round(x * 100) / 100;

function editableFocused(): boolean {
  const el = document.activeElement as HTMLElement | null;
  if (!el) return false;
  return el.tagName === "TEXTAREA" || el.tagName === "INPUT" || el.isContentEditable;
}

let kbHeight = 0;
let vkHeight = 0;
let vvStale = false;

/** Whether the app is ignoring a stale keyboard-sized visualViewport (see installViewport). */
export function visualViewportStale(): boolean {
  return vvStale;
}

/** Tests only. */
export function setViewportStaleForTest(stale: boolean): void {
  vvStale = stale;
}

/** Current software keyboard height in CSS px (0 when closed). */
export function keyboardHeight(): number {
  return Math.max(kbHeight, vkHeight);
}

/** Whether a software keyboard is currently showing. */
export function keyboardOpen(): boolean {
  return keyboardHeight() >= KEYBOARD_MIN_PX;
}

/** Tests only. */
export function setKeyboardHeightForTest(h: number): void {
  kbHeight = h;
  vkHeight = 0;
}

interface VirtualKeyboardLike extends EventTarget {
  overlaysContent: boolean;
  boundingRect: DOMRectReadOnly;
}

/**
 * Keeps `--vvh`/`--vv-top` on `root` in step with the visual viewport and
 * `data-kb="open"` while a keyboard shows. Returns a cleanup function.
 *
 * Changes are written in the event handler itself, not in a later rAF:
 * visualViewport `resize`/`scroll` fire during the rendering steps, before
 * this frame's animation callbacks and paint, so writing now lands in the
 * same frame. Deferring to rAF painted one frame with the composer under the
 * keyboard (or above a phantom gap). Unchanged values are not rewritten.
 */
export function installViewport(root: HTMLElement): () => void {
  const vv = window.visualViewport;
  const vk = (navigator as Navigator & { virtualKeyboard?: VirtualKeyboardLike }).virtualKeyboard;
  let active = true;

  const layoutHeight = () => document.documentElement.clientHeight || window.innerHeight;

  // iOS 27 standalone: when the keyboard closes while the app is in the
  // background (the composer blurs on hide), visualViewport keeps reporting
  // the keyboard-open height after resume (392 of 812) with no keyboard drawn
  // and never corrects itself, so the composer sat mid-screen (S7). An iOS
  // software keyboard only shows for a focused editable element, so until
  // something is focused again after a resume, a short viewport is stale.
  let resumed = false;

  // Where `interactive-widget=resizes-content` is honoured (a real iPhone in
  // standalone; not the iOS 27 simulator), the layout viewport shrinks with
  // the keyboard, so layout minus visual height reads 0 and the composer
  // kept its home-indicator padding above the keyboard. So the keyboard is
  // also measured against the full height at this width: taken while nothing
  // editable is focused (no software keyboard shows then), and kept as the
  // largest height seen while something is.
  let fullW = window.innerWidth;
  let fullH = layoutHeight();

  const apply = () => {
    if (!active) return;
    const focused = editableFocused();
    const stale = !!vv && resumed && !focused && ((vv as { scale?: number }).scale ?? 1) === 1;
    vvStale = stale;
    const lh = layoutHeight();
    if (window.innerWidth !== fullW || !focused) {
      fullW = window.innerWidth;
      fullH = lh;
    } else {
      fullH = Math.max(fullH, lh);
    }
    const v = vv && !stale
      ? computeViewportVars(vv, lh)
      : { vvh: vv ? lh : window.innerHeight, top: 0, keyboard: 0 };
    kbHeight = vv && !stale && focused
      ? Math.max(v.keyboard, Math.round(fullH - Math.max(0, vv.height)))
      : v.keyboard;
    const s = root.style;
    const vvh = `${v.vvh}px`;
    const top = `${v.top}px`;
    if (s.getPropertyValue("--vvh") !== vvh) s.setProperty("--vvh", vvh);
    if (s.getPropertyValue("--vv-top") !== top) s.setProperty("--vv-top", top);
    const cramped = v.vvh < CRAMPED_PX;
    if (cramped && root.dataset.cramped !== "1") root.dataset.cramped = "1";
    else if (!cramped && root.dataset.cramped !== undefined) delete root.dataset.cramped;
    const open = keyboardOpen();
    if (open && root.dataset.kb !== "open") root.dataset.kb = "open";
    else if (!open && root.dataset.kb !== undefined) delete root.dataset.kb;
  };

  // iOS can update visualViewport a frame before it fires resize (seen
  // when a swipe dismisses the keyboard): that frame painted the composer
  // above a 330 px phantom gap. Around focus changes and viewport resizes,
  // re-check every frame until the viewport has been still for a while.
  let raf = 0;
  let still = 0;
  let lastH = -1;
  let lastTop = -1;
  const tick = () => {
    raf = 0;
    if (!active || !vv) return;
    if (vv.height !== lastH || vv.offsetTop !== lastTop) {
      lastH = vv.height;
      lastTop = vv.offsetTop;
      still = 0;
      apply();
    } else if (++still >= SETTLE_FRAMES) {
      return;
    }
    raf = requestAnimationFrame(tick);
  };
  const watch = () => {
    if (!vv) return;
    still = 0;
    if (!raf) raf = requestAnimationFrame(tick);
  };

  const onFocusIn = () => {
    resumed = false;
    watch();
  };

  const onVisibility = () => {
    if (document.visibilityState !== "visible") return;
    resumed = true;
    apply();
    watch();
  };

  const onResize = () => {
    apply();
    watch();
  };

  const onScroll = () => {
    // The document never scrolls; undo any pan of the layout viewport.
    if (window.scrollY !== 0) window.scrollTo(0, 0);
    apply();
  };

  const onGeometry = () => {
    vkHeight = vk ? Math.round(vk.boundingRect.height) : 0;
    apply();
  };

  if (vk) {
    try {
      vk.overlaysContent = true;
      root.classList.add("vk");
      vk.addEventListener("geometrychange", onGeometry);
    } catch {
      // Not allowed here (e.g. in an iframe); fall back to visualViewport.
    }
  }
  if (vv) {
    vv.addEventListener("resize", onResize);
    vv.addEventListener("scroll", onScroll);
    document.addEventListener("focusin", onFocusIn);
    document.addEventListener("focusout", watch);
    document.addEventListener("visibilitychange", onVisibility);
  } else {
    window.addEventListener("resize", apply);
  }
  window.addEventListener("scroll", onScroll, { passive: true });
  apply();

  return () => {
    active = false;
    if (raf) cancelAnimationFrame(raf);
    vv?.removeEventListener("resize", onResize);
    document.removeEventListener("focusin", onFocusIn);
    document.removeEventListener("focusout", watch);
    document.removeEventListener("visibilitychange", onVisibility);
    vv?.removeEventListener("scroll", onScroll);
    if (!vv) window.removeEventListener("resize", apply);
    window.removeEventListener("scroll", onScroll);
    vk?.removeEventListener("geometrychange", onGeometry);
  };
}
