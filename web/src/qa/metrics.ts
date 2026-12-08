// QA instrumentation ("measuring native feel instead of eyeballing it").
//
// Only in QA builds (made with VITE_QA=1), and loaded only when the app is
// opened with `?qa=1`, by a dynamic import in main.tsx, so it never weighs on
// the first screen and other builds leave it out. It
// records samples, labels each with the current scenario, and every 500 ms
// POSTs them to the Go server's /debug/metrics (run with --qa) as
//   { scenario, ua, standalone, build, samples: [{ k, t, v, ... }] }
// (`build` is the build ID that recorded them).
// GET /debug/metrics/summary turns them into pass/fail numbers per scenario.
//
// Sample kinds (`t` is performance.now() in ms):
//   vv        visualViewport changed: v = height, top = offsetTop
//   gap       composer bottom vs. visible viewport bottom (px, must be 0 ± 1):
//             v = visibleBottom - composerBottom (> 0: a gap, < 0: overlap)
//   scrollY   the document scrolled under the user (must stay 0): window.scrollY
//             when it changed, unless the app root followed the pan
//             (viewport.ts shifts it by --vv-top), which leaves the screen
//             unchanged; then 0. iOS animates a reveal pan the app can't cancel
//             (switching to the taller emoji keyboard, S8): the root follows
//             it every frame and the app scrolls back to 0.
//   pan       raw window.scrollY when it changed (diagnostic, not summarized)
//   noroom    the visible area is shorter than the composer (v = its height):
//             no gap can be measured (diagnostic, not summarized)
//   jump      the message list moved by more than 2 px without user input
//             (v = px). Measured on screen, like the virtualizer's anchor:
//             the row crossing the list's bottom edge keeps its offset from
//             that edge from frame to frame unless the user scrolls, or the
//             list stays pinned to the bottom. (A scrollTop change that
//             compensates a height change is not a jump; content moving
//             under a still finger is.)
//   mv        diagnostic, not summarized: per frame while content coasts
//             after a drag or wheel (finger lifted, not pinned to the bottom),
//             how far the anchor row moved (v = px), with the list's
//             scrollTop (st) and its content's translate (tf). The momentum
//             check that may record a jump reads the same motion.
//   shift     layout shift value (PerformanceObserver "layout-shift", without
//             recent input; Chromium only)
//   longtask  long task duration (ms; Chromium only)
//   frame     animation-frame gap over 20 ms (ms; not counted while hidden)
//   dbg       diagnostics, not summarized: the geometry at viewport changes,
//             and (why "trace") the list and its anchor row every frame for
//             1.5 s after the list resizes (rotation)
//   i2p       input-to-paint latency of a send (tap on the send button, or
//             Enter in the composer): event time to the frame after it.

import { visualViewportStale } from "../chat/viewport";

/** The events the QA listens to: window's, and the document's visibilitychange. */
type QAEvents = WindowEventMap & Pick<DocumentEventMap, "visibilitychange">;

export type SampleKind = "vv" | "gap" | "scrollY" | "jump" | "shift" | "longtask" | "frame" | "i2p" | "mv" | "dbg" | "pan" | "noroom";

export interface Sample {
  k: SampleKind;
  t: number;
  v: number;
  [extra: string]: unknown;
}

export interface QAOptions {
  /** Where batches are POSTed, normally "/debug/metrics". */
  endpoint: string;
  /** The scenario label when window.__qa.setScenario has not set one. */
  scenario: () => string;
  /**
   * Polled every batch for a scenario label set by a driver that can't run
   * JavaScript in the page (the iOS Simulator): GET → { scenario }. A
   * non-empty label different from the current one is applied with
   * setScenario.
   */
  driver?: string;
  /**
   * Shows a small badge (top right, over the header) with the build ID and
   * the current scenario: the "hidden QA menu" the simulator screenshots read
   * the build from. Fixed and pointer-transparent, so it never moves the
   * layout or takes a tap.
   */
  badge?: boolean;
}

export interface QAHandle {
  record(k: SampleKind, v: number, extra?: Record<string, unknown>): void;
  /** Labels the samples recorded from now on (simulator drivers call this). */
  setScenario(name: string): void;
  scenario(): string;
  /** Posts what is queued now. */
  flush(): Promise<void>;
  stop(): void;
}

const BATCH_MS = 500;
const MAX_QUEUE = 5000;
const FRAME_GAP_MS = 20;
const JUMP_PX = 2;
/** Frames per window when checking momentum for jumps. */
const MOMENTUM_WINDOW = 4;
/** Still frames after which motion resuming is a new gesture, not momentum. */
const REST_FRAMES = 2;
const GAP_EPSILON_PX = 0.5;
/**
 * A finger touching down stops (or, flicking the other way, turns) momentum
 * in the compositor at once, but its touchstart reaches the page up to a few
 * frames later. A momentum verdict waits this long for such a touch.
 */
const CATCH_MS = 120;
/** Input this recent (or a scroll chained to it, e.g. momentum) counts as the user scrolling. */
const USER_INPUT_MS = 300;
const NAV_KEYS = new Set(["PageUp", "PageDown", "Home", "End", "ArrowUp", "ArrowDown", " ", "Enter"]);

interface VirtualKeyboardLike {
  overlaysContent: boolean;
  boundingRect: DOMRectReadOnly;
}

const round = (n: number) => Math.round(n * 100) / 100;

function isEditable(t: EventTarget | null): boolean {
  const el = t as HTMLElement | null;
  return !!el && (el.tagName === "TEXTAREA" || el.tagName === "INPUT" || el.isContentEditable === true);
}

export function startQA(opts: QAOptions): QAHandle {
  let override: string | null = null;
  let queue: (Sample & { scenario: string })[] = [];
  let stopped = false;
  let posting: Promise<void> = Promise.resolve();
  const cleanups: (() => void)[] = [];
  /** Listens on window, document or the visual viewport until stop(). */
  const on = <K extends keyof QAEvents>(
    target: EventTarget | null | undefined,
    type: K,
    fn: (e: QAEvents[K]) => void,
    o?: AddEventListenerOptions,
  ) => {
    if (!target) return;
    const l = fn as EventListener;
    target.addEventListener(type, l, o);
    cleanups.push(() => target.removeEventListener(type, l, o));
  };

  const scenario = () => override ?? opts.scenario();
  const now = () => performance.now();

  const record: QAHandle["record"] = (k, v, extra) => {
    if (stopped) return;
    queue.push({ ...extra, k, t: Math.round(now()), v: round(v), scenario: scenario() });
    if (queue.length > MAX_QUEUE) queue.splice(0, queue.length - MAX_QUEUE);
  };

  const standalone = () => {
    try {
      return matchMedia("(display-mode: standalone)").matches || (navigator as Navigator & { standalone?: boolean }).standalone === true;
    } catch {
      return false;
    }
  };

  const post = async (batch: typeof queue) => {
    // One POST per scenario, in recording order.
    const groups: [string, Sample[]][] = [];
    for (const { scenario: sc, ...s } of batch) {
      const last = groups[groups.length - 1];
      if (last && last[0] === sc) last[1].push(s);
      else groups.push([sc, [s]]);
    }
    for (let i = 0; i < groups.length; i++) {
      const [sc, samples] = groups[i];
      try {
        const res = await fetch(opts.endpoint, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            scenario: sc,
            ua: navigator.userAgent,
            standalone: standalone(),
            build: __BUILD_ID__,
            samples,
          }),
          keepalive: true,
        });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
      } catch {
        // Server not up yet: keep the unsent samples for the next batch.
        const rest = groups.slice(i).flatMap(([s2, xs]) => xs.map((x) => ({ ...x, scenario: s2 })));
        queue = [...rest, ...queue].slice(-MAX_QUEUE);
        return;
      }
    }
  };

  const flush = (): Promise<void> => {
    posting = posting.then(() => {
      if (queue.length === 0) return;
      const batch = queue;
      queue = [];
      return post(batch);
    });
    return posting;
  };

  let polling = false;
  const pollDriver = async () => {
    // Background tabs (old QA pages left open in Safari) keep their label,
    // so their samples never land in the scenario being run.
    if (!opts.driver || polling || stopped || document.visibilityState !== "visible") return;
    polling = true;
    try {
      const res = await fetch(opts.driver, { cache: "no-store" });
      if (res.ok) {
        const { scenario: name } = (await res.json()) as { scenario?: string };
        if (name && name !== override && !stopped) setScenario(name);
      }
    } catch {
      // Server not up: try again next tick.
    } finally {
      polling = false;
    }
  };

  const timer = setInterval(() => {
    void pollDriver();
    void flush();
  }, BATCH_MS);
  cleanups.push(() => clearInterval(timer));

  // ---- visualViewport ------------------------------------------------------
  const vv = window.visualViewport;
  // Diagnostics (k "dbg", ignored by the summary): the whole geometry at a
  // viewport change, for reading failures without a Web Inspector.
  const recordGeometry = (why: string) => {
    const app = document.getElementById("app");
    const composer = document.querySelector("[data-composer]");
    const r = (el: Element | null) => {
      if (!el) return null;
      const b = el.getBoundingClientRect();
      return [round(b.top), round(b.bottom)];
    };
    record("dbg", 0, {
      why,
      innerH: window.innerHeight,
      clientH: document.documentElement.clientHeight,
      vvH: vv ? round(vv.height) : null,
      vvTop: vv ? round(vv.offsetTop) : null,
      vvPageTop: vv ? round(vv.pageTop) : null,
      scrollY: window.scrollY,
      app: r(app),
      composer: r(composer),
      vvh: app?.style.getPropertyValue("--vvh"),
      vvTopVar: app?.style.getPropertyValue("--vv-top"),
      kb: app?.dataset.kb ?? null,
      focus: document.activeElement?.tagName ?? null,
    });
  };
  let lastVV = { h: -1, top: -1 };
  const onVV = () => {
    if (!vv) return;
    const h = round(vv.height);
    const top = round(vv.offsetTop);
    if (h === lastVV.h && top === lastVV.top) return;
    lastVV = { h, top };
    record("vv", h, { top });
    recordGeometry("vv");
  };
  if (vv) {
    on(vv, "resize", onVV);
    on(vv, "scroll", onVV);
    onVV();
  }

  // ---- user input (to tell user scrolls from unexpected jumps) -------------
  let lastUser = -Infinity;
  let touching = false;
  const user = () => {
    lastUser = now();
  };
  const userActive = () => touching || now() - lastUser < USER_INPUT_MS;
  // Momentum only follows a drag or a wheel; after a tap, motion is the
  // app's own (e.g. "jump to latest" jumping close and easing in).
  let dragged = false;
  // A new touch starts a new gesture: a flick landing mid-fling (all its
  // touch events between two frames) speeds the fling up, legitimately.
  let newGesture = false;
  /** Momentum verdicts waiting out CATCH_MS (see there). */
  const pendingMomentum = new Set<ReturnType<typeof setTimeout>>();
  const caught = () => {
    for (const t of pendingMomentum) clearTimeout(t);
    pendingMomentum.clear();
  };
  on(window, "wheel", () => { dragged = true; user(); }, { passive: true, capture: true });
  on(window, "touchstart", () => { caught(); touching = true; dragged = false; newGesture = true; user(); }, { passive: true, capture: true });
  on(window, "touchmove", () => { dragged = true; user(); }, { passive: true, capture: true });
  for (const type of ["touchend", "touchcancel"] as const) {
    on(window, type, () => { touching = false; user(); }, { passive: true, capture: true });
  }
  on(window, "pointerdown", user, { passive: true, capture: true });
  on(
    window,
    "keydown",
    (e) => {
      if (!isEditable(e.target) || NAV_KEYS.has(e.key)) user();
    },
    { capture: true },
  );
  // Momentum scrolling keeps firing scroll events after the finger lifts:
  // a scroll that follows user input closely continues it.
  on(
    document,
    "scroll",
    () => {
      if (userActive()) user();
    },
    { passive: true, capture: true },
  );

  // ---- input-to-paint on sends ---------------------------------------------
  // When the app's send handler finished: a window listener in the bubble
  // phase runs after the send button's click handler (or the form's submit).
  let submitted = 0;
  on(window, "submit", () => { submitted = now(); });
  on(window, "click", (e) => {
    if ((e.target as Element | null)?.closest?.("[data-composer] button")) submitted = now();
  });
  const measurePaint = (start: number, input: string) => {
    // Breakdown for diagnosis: q = event queued before dispatch, h = the
    // send handler done (tap only), raf = the frame callback.
    const q = round(now() - start);
    submitted = 0;
    requestAnimationFrame(() => {
      const raf = round(now() - start);
      const h = submitted ? round(submitted - start) : null;
      // The frame is being produced; the task after it runs once it painted.
      setTimeout(() => record("i2p", now() - start, { input, q, h, raf }), 0);
    });
  };
  on(
    document,
    "click",
    (e) => {
      const btn = (e.target as Element | null)?.closest?.("[data-composer] button");
      if (btn) measurePaint(e.timeStamp || now(), "tap");
    },
    { capture: true },
  );
  on(
    document,
    "keydown",
    (e) => {
      if (e.key !== "Enter" || e.shiftKey || e.isComposing) return;
      const t = e.target as Element | null;
      if (t?.closest?.("[data-composer]")) {
        // Measure only if the composer actually sent (it clears the field).
        const ta = t as HTMLTextAreaElement;
        const before = ta.value;
        const start = e.timeStamp || now();
        queueMicrotask(() => {
          if (before.trim() !== "" && ta.value === "") measurePaint(start, "enter");
        });
      }
    },
    { capture: false },
  );

  // ---- performance observers -----------------------------------------------
  const supported: readonly string[] =
    typeof PerformanceObserver !== "undefined" ? (PerformanceObserver.supportedEntryTypes ?? []) : [];
  const observe = (type: string, fn: (e: PerformanceEntry) => void) => {
    if (!supported.includes(type)) return;
    const po = new PerformanceObserver((list) => list.getEntries().forEach(fn));
    try {
      po.observe({ type, buffered: true });
      cleanups.push(() => po.disconnect());
    } catch {
      // Unsupported in this engine.
    }
  };
  observe("layout-shift", (e) => {
    const ls = e as PerformanceEntry & { value: number; hadRecentInput: boolean };
    if (!ls.hadRecentInput) record("shift", ls.value);
  });
  observe("longtask", (e) => record("longtask", e.duration));

  // ---- per-frame checks: frame gaps, scrollY, composer gap, list jumps ------
  let lastFrame = 0;
  let lastScrollY = 0;
  let lastPan = 0;
  let lastGap: number | null = null;
  let lastNoRoom: number | null = null;
  let anchor: { el: Element; off: number } | null = null;
  let wasAtBottom = false;
  let raf = 0;

  // While the app ignores a stale keyboard-sized visualViewport (iOS 27
  // standalone after a resume, S7), the visible area is the layout viewport.
  const useVV = () => !!vv && !visualViewportStale();
  const visibleBottom = (): number => {
    let bottom = useVV() ? vv!.offsetTop + vv!.height : window.innerHeight;
    const vk = (navigator as Navigator & { virtualKeyboard?: VirtualKeyboardLike }).virtualKeyboard;
    if (vk?.overlaysContent && vk.boundingRect.height > 0) bottom = Math.min(bottom, vk.boundingRect.top);
    return bottom;
  };

  /** The visible bottom as the frame's callbacks saw it. */
  let frameBottom: number | null = null;
  /** visualViewport.offsetTop as the frame's callbacks saw it. */
  let frameTop: number | null = null;
  /** window.scrollY as the frame's callbacks saw it. */
  let frameScrollY: number | null = null;
  /** The list's size as the frame's callbacks saw it. */
  let frameList: { w: number; h: number } | null = null;
  const listSize = (): { w: number; h: number } | null => {
    const list = document.querySelector<HTMLElement>("main.list");
    return list ? { w: list.clientWidth, h: list.clientHeight } : null;
  };
  const checkGap = () => {
    const composer = document.querySelector("[data-composer]");
    if (!composer) return;
    // The viewport changed after this frame's callbacks ran (iOS updates
    // visualViewport asynchronously): nobody could follow it in this frame,
    // so check what the next frame paints.
    if (frameBottom !== null && Math.abs(visibleBottom() - frameBottom) >= GAP_EPSILON_PX) return;
    // Likewise a document pan: iOS reports a fixed element's rect relative to
    // the scrolled document, so it moves the composer's rect with it.
    if (frameScrollY !== null && window.scrollY !== frameScrollY) return;
    const rect = composer.getBoundingClientRect();
    // No room: Safari's bars and the keyboard leave a visible area shorter
    // than the composer (iPhone landscape: visualViewport reports -32 or a
    // few px). Nothing can sit on the keyboard then; the app keeps typing
    // working blind and must recover when the room comes back (S12).
    const room = useVV() ? vv!.height : window.innerHeight;
    if (room < rect.height) {
      if (lastNoRoom !== round(room)) {
        lastNoRoom = round(room);
        record("noroom", lastNoRoom);
        recordGeometry("noroom");
      }
      lastGap = null;
      return;
    }
    lastNoRoom = null;
    const gap = round(visibleBottom() - rect.bottom);
    if (lastGap === null || Math.abs(gap - lastGap) >= GAP_EPSILON_PX) {
      lastGap = gap;
      record("gap", gap);
      recordGeometry("gap");
    }
  };

  let lastListSize: { w: number; h: number } | null = null;
  let traceUntil = 0;
  const motions: number[] = [];
  let lastWindow: number | null = null;
  /** Windows since the finger lifted. The first may still be the drag being applied. */
  let windows = 0;
  /** Frames in a row the content stood still during momentum. */
  let restFrames = 0;
  const checkJump = () => {
    const list = document.querySelector<HTMLElement>("main.list");
    if (!list) {
      anchor = null;
      wasAtBottom = false;
      return;
    }
    // The list resized after this frame's callbacks ran (a rotation lands
    // between frames): the app's ResizeObserver restores the rows in the
    // next frame, before it paints. Keep the anchor and check that frame.
    const midResize = !!frameList && (list.clientWidth !== frameList.w || list.clientHeight !== frameList.h);
    // Diagnostics: a per-frame trace of the list around a resize.
    if (lastListSize && (list.clientWidth !== lastListSize.w || list.clientHeight !== lastListSize.h)) traceUntil = now() + 1500;
    lastListSize = { w: list.clientWidth, h: list.clientHeight };
    if (now() < traceUntil) {
      const a = anchor && anchor.el.isConnected ? anchor : null;
      record("dbg", 0, {
        why: "trace",
        mid: midResize,
        fl: frameList,
        w: list.clientWidth,
        h: list.clientHeight,
        st: round(list.scrollTop),
        sh: list.scrollHeight,
        lb: round(list.getBoundingClientRect().bottom),
        aid: a ? (a.el as HTMLElement).dataset.id?.slice(-6) : null,
        aoff: a ? round(a.off) : null,
        anow: a ? round(a.el.getBoundingClientRect().bottom - list.getBoundingClientRect().bottom) : null,
        ah: a ? round(a.el.getBoundingClientRect().height) : null,
        pin: list.dataset.pinned,
        ua: userActive(),
      });
    }
    if (midResize) return;
    // Likewise a document pan landing after this frame's callbacks (iOS pans
    // a standalone app by the status bar's height ~300 ms after rotating
    // back, and the app scrolls it back next frame): iOS then reports the
    // fixed list's rects against the panned document, the rows by twice the
    // pan. Keep the anchor and check the next frame, as the gap check does.
    if (frameScrollY !== null && window.scrollY !== frameScrollY) return;
    const bottom = list.getBoundingClientRect().bottom;
    // Pinned: at the bottom, or following it (MessageList marks the list
    // data-pinned="1" while the virtualizer sticks to the bottom: a reply
    // growing below the fold and eased into view).
    const atBottom = list.scrollHeight - list.scrollTop - list.clientHeight <= JUMP_PX || list.dataset.pinned === "1";
    // How far last frame's anchor row moved relative to the list's bottom.
    // Staying pinned to the bottom (a new or growing last message) is the
    // intended stick-to-bottom behavior, not a jump.
    if (anchor && anchor.el.isConnected && !userActive() && !(wasAtBottom && atBottom)) {
      const dy = anchor.el.getBoundingClientRect().bottom - bottom - anchor.off;
      if (Math.abs(dy) > JUMP_PX) record("jump", round(dy), { dist: round(list.scrollHeight - list.scrollTop - list.clientHeight), wasAtBottom });
    }
    // During momentum (finger lifted, content still moving) content should
    // decelerate smoothly. A change the check above can't see (it treats
    // momentum as user input) is a jump: a correction fighting the fling, the
    // fling cut short, or content skipping ahead. Motion is compared in
    // 4-frame windows because rAF and the compositor's scroll updates drift
    // in and out of phase (single frames read 0, then double).
    if (newGesture) {
      newGesture = false;
      restFrames = 0;
      motions.length = 0;
      lastWindow = null;
      windows = 0;
    }
    if (anchor && anchor.el.isConnected && !touching && dragged && userActive() && !(wasAtBottom && atBottom)) {
      const motion = anchor.el.getBoundingClientRect().bottom - bottom - anchor.off;
      record("mv", round(motion), {
        st: round(list.scrollTop),
        tf: (list.querySelector<HTMLElement>(":scope > .list-content")?.style.transform || "").replace(/translate3d\(0(px)?, |, 0(px)?\)/g, ""),
      });
      // Content at rest for a few frames that starts moving again was set
      // going anew (iOS momentum never pauses and resumes): a new gesture.
      // Simulator swipes replay the drag after touchend in bursts with rests
      // in between, then hand off to momentum at the release velocity.
      // A fling that stops dead is still caught by the window it stops in.
      if (Math.abs(motion) < 1) {
        restFrames++;
      } else {
        if (restFrames >= REST_FRAMES) {
          motions.length = 0;
          lastWindow = null;
          windows = 0;
        }
        restFrames = 0;
      }
      motions.push(motion);
      if (motions.length === MOMENTUM_WINDOW) {
        const w = motions.reduce((x, y) => x + y, 0);
        motions.length = 0;
        windows++;
        // Compare from the second window on: the scroll can trail the touch
        // events, so the first window after touchend may mix rest and drag.
        if (lastWindow !== null && windows >= 3 && Math.abs(lastWindow) > 20) {
          const faster = Math.abs(w) > Math.abs(lastWindow) * 1.15 + 60;
          const reversed = w * lastWindow < 0 && Math.abs(w) > 40;
          // A fling running into the top or bottom edge stops there.
          const atEdge = list.scrollTop <= 1 || list.scrollHeight - list.scrollTop - list.clientHeight <= 1;
          const halted = !atEdge && Math.abs(lastWindow) > 300 && Math.abs(w) < Math.abs(lastWindow) * 0.25;
          if (faster || reversed || halted) {
            const v = round(w - lastWindow);
            const momentum = faster ? "skip" : reversed ? "reverse" : "stop";
            // A slowdown or turn may be a finger catching the fling: unless a
            // touch follows, it is a jump. Speeding up without a touch is one
            // either way.
            if (faster) {
              record("jump", v, { momentum });
            } else {
              const timer = setTimeout(() => {
                pendingMomentum.delete(timer);
                if (!stopped) record("jump", v, { momentum });
              }, CATCH_MS);
              pendingMomentum.add(timer);
            }
          }
        }
        lastWindow = w;
      }
    } else {
      motions.length = 0;
      lastWindow = null;
      windows = 0;
      restFrames = 0;
    }
    // The new anchor: the row crossing the list's bottom edge (or the last
    // row above it).
    let found: { el: Element; off: number } | null = null;
    const rows = list.querySelectorAll(":scope > .list-content > [data-id]");
    for (let i = rows.length - 1; i >= 0; i--) {
      const r = rows[i].getBoundingClientRect();
      if (r.top < bottom) {
        found = { el: rows[i], off: r.bottom - bottom };
        break;
      }
    }
    anchor = found;
    wasAtBottom = atBottom;
  };

  const afterPaint = () => {
    if (stopped || document.visibilityState !== "visible") return;
    const pan = window.scrollY;
    if (pan !== lastPan) {
      lastPan = pan;
      record("pan", pan);
    }
    // What moved on screen. A pan of the visual viewport (offsetTop > 0,
    // as this frame's callbacks saw it: iOS scrolls asynchronously, so by
    // now it may be a frame further) that the root followed (--vv-top)
    // moved nothing. The document scrolling with no such pan moves it all.
    const app = document.getElementById("app");
    const rootTop = app ? Number.parseFloat(app.style.getPropertyValue("--vv-top")) : Number.NaN;
    const followed =
      pan !== 0 && frameTop !== null && frameTop >= GAP_EPSILON_PX && Math.abs(rootTop - frameTop) < GAP_EPSILON_PX;
    const y = followed ? 0 : pan;
    // The pan landed after this frame's callbacks (iOS scrolls
    // asynchronously; on resume it reveals the focused field between
    // frames): the app sees it in the next frame's viewport events, so
    // check what the next frame paints.
    const midFrame = frameScrollY !== null && pan !== frameScrollY;
    if (!midFrame && y !== lastScrollY) {
      lastScrollY = y;
      record("scrollY", y);
    }
    checkGap();
    checkJump();
  };

  const frame = (ts: number) => {
    if (stopped) return;
    if (document.visibilityState === "visible") {
      if (lastFrame > 0 && ts - lastFrame > FRAME_GAP_MS) record("frame", ts - lastFrame);
      lastFrame = ts;
      frameBottom = visibleBottom();
      frameTop = vv ? vv.offsetTop : null;
      frameScrollY = window.scrollY;
      frameList = listSize();
      // Check what was painted: after this frame's ResizeObserver callbacks
      // and layout effects (which restore the list's scroll position), not
      // the half-done state an rAF callback sees mid-frame.
      setTimeout(afterPaint, 0);
    } else {
      lastFrame = 0;
    }
    raf = requestAnimationFrame(frame);
  };
  raf = requestAnimationFrame(frame);
  cleanups.push(() => cancelAnimationFrame(raf));
  on(document, "focusin", () => recordGeometry("focusin"));
  on(document, "focusout", () => recordGeometry("focusout"));
  on(document, "visibilitychange", () => {
    lastFrame = 0;
    if (document.visibilityState === "hidden") void flush();
  });
  on(window, "pagehide", () => void flush());

  let badgeEl: HTMLElement | null = null;
  const renderBadge = () => {
    if (badgeEl) badgeEl.textContent = `${__BUILD_ID__} · ${scenario()}`;
  };
  if (opts.badge && typeof document !== "undefined") {
    badgeEl = document.createElement("div");
    badgeEl.dataset.qaBadge = "";
    badgeEl.setAttribute("aria-hidden", "true");
    badgeEl.style.cssText =
      "position:fixed;z-index:9999;top:calc(env(safe-area-inset-top,0px) + 2px);right:calc(env(safe-area-inset-right,0px) + 4px);" +
      "font:10px/1.2 ui-monospace,Menlo,monospace;padding:1px 4px;border-radius:4px;background:rgba(127,127,127,.18);" +
      "color:inherit;pointer-events:none;max-width:60vw;white-space:nowrap;overflow:hidden;text-overflow:ellipsis";
    document.body.appendChild(badgeEl);
    renderBadge();
    const el = badgeEl;
    cleanups.push(() => el.remove());
  }

  const setScenario = (name: string) => {
    override = name;
    renderBadge();
    // Start the scenario with fresh baselines so its summary has them.
    lastGap = null;
    lastScrollY = Number.NaN;
    lastPan = Number.NaN;
    lastVV = { h: -1, top: -1 };
    onVV();
  };

  const handle: QAHandle = {
    record,
    setScenario,
    scenario,
    flush,
    stop() {
      stopped = true;
      caught();
      for (const c of cleanups.splice(0)) c();
      if (window.__qa === api) delete window.__qa;
    },
  };
  const api = { setScenario, scenario, flush };
  window.__qa = api;
  return handle;
}
