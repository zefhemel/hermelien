// The list's scroll position: applies the virtualizer's scrollTop to the
// scroller, and tells the virtualizer about the user's scrolls.
//
// Momentum. Writing scrollTop during an iOS fling fights the momentum scroll.
// So while a touch scroll is in flight, a correction is applied as a transform
// on the content ("deviation") and folded into scrollTop in one frame once the
// scroll comes to rest.
//
// Following the bottom: while the user is at the bottom, content growth (a
// reply streaming in, a new message) is followed with a short eased scroll
// instead of a jump per line. Viewport changes (the keyboard opening) still
// snap instantly. Any user input cancels the follow. Sending pins the list back
// to the bottom, and "jump to latest" appears when the user has scrolled away.

import { reducedMotion } from "../../model";
import type { Range, Virtualizer } from "../virtualizer";
import { sameRange } from "./ListModel";

/** Time constant of the follow-the-bottom ease. */
const FOLLOW_TAU_MS = 70;
/** Scroll events this long after user input are the user's. */
const USER_SCROLL_MS = 300;
/** A gap between scroll events longer than this ends a momentum scroll. */
const MOMENTUM_GAP_MS = 150;
/** How far from the bottom before "jump to latest" shows. */
export const AWAY_PX = 240;
/** A scroll with no new scroll event for this long has come to rest. */
const SCROLL_REST_MS = 140;
/** Background measuring pauses this long after the user's last scroll. */
const MEASURE_REST_MS = 250;
/**
 * iOS scrolls asynchronously: a scrollTop write made before the previous one
 * has round-tripped to the scrolling thread is undone by that one's echo, and
 * the frame paints the old position (a bounce). Background measuring moves
 * scrollTop whenever rows above the viewport change height, so it waits this
 * long after any write.
 */
const SCROLL_WRITE_SETTLE_MS = 120;
/** Where "jump to chat" puts a card: this far below the list's top (clears the header). */
const JUMP_TOP_PX = 120;

/** smooth: ease to the bottom if pinned; snap: set now; auto: keep any running follow. */
export type RestoreMode = "smooth" | "snap" | "auto";

export interface ScrollHooks {
  /** The scrolled content: a deviation is applied to it as a transform. */
  content: HTMLElement;
  /** The range the DOM shows; restore re-renders first when the virtualizer's moved. */
  rendered(): Range;
  rerender(): void;
  /** The user scrolled or jumped: whether the list is now away from the bottom. */
  away(isAway: boolean): void;
  /** After a user scroll was applied (page in older history). */
  scrolled?(): void;
  /** The list started or stopped sticking to the bottom. */
  pinned?(isPinned: boolean): void;
}

const now = () => performance.now();

export class ScrollController {
  readonly #el: HTMLElement;
  readonly #v: Virtualizer;
  readonly #hooks: ScrollHooks;
  /** Content offset applied as a transform while a touch scroll is in flight. */
  #dev = 0;
  #touching = false;
  /** Mouse button down on the list (a scrollbar drag). */
  #pointerDown = false;
  /** Scroll events before this time follow user input (wheel, touch, keys, momentum). */
  #userUntil = 0;
  /** The scroller's clientHeight the virtualizer last saw. */
  #clientH: number;
  // Not 0: now() counts from navigation, so 0 would read as "the user just
  // scrolled" for the first SCROLL_REST_MS of every launch and block restores.
  #lastScrollAt = Number.NEGATIVE_INFINITY;
  /** When restore() last wrote scrollTop. */
  #wroteAt = Number.NEGATIVE_INFINITY;
  #restTimer: ReturnType<typeof setTimeout> | undefined;
  /** A smooth restore was requested while a re-render was pending. */
  #smoothPending = false;
  #follow = { active: false, raf: 0, last: 0 };
  #disposed = false;
  readonly #off: (() => void)[] = [];

  constructor(el: HTMLElement, v: Virtualizer, hooks: ScrollHooks) {
    this.#el = el;
    this.#v = v;
    this.#hooks = hooks;
    this.#clientH = el.clientHeight;
    // Any user input takes over from the follow, and marks the scroll events
    // that follow as the user's (only those may move or unpin the list).
    const markUser = () => {
      this.#userUntil = now() + USER_SCROLL_MS;
    };
    const cancel = () => {
      markUser();
      this.#stopFollow(true);
    };
    const onTouchEnd = () => {
      this.#touching = false;
      this.#lastScrollAt = now();
      markUser();
      this.settleLater();
    };
    const passive = { passive: true } as const;
    const on = (t: EventTarget, type: string, fn: () => void, opts?: AddEventListenerOptions) => {
      t.addEventListener(type, fn, opts);
      this.#off.push(() => t.removeEventListener(type, fn));
    };
    on(el, "scroll", () => this.onScroll());
    on(el, "wheel", cancel, passive);
    on(el, "touchstart", () => {
      cancel();
      this.#touching = true;
    }, passive);
    on(el, "touchmove", markUser, passive);
    on(el, "touchend", onTouchEnd, passive);
    on(el, "touchcancel", onTouchEnd, passive);
    on(el, "pointerdown", () => {
      cancel();
      this.#pointerDown = true;
    }, passive);
    const onPointerUp = () => {
      if (!this.#pointerDown) return;
      this.#pointerDown = false;
      markUser();
    };
    on(window, "pointerup", onPointerUp, passive);
    on(window, "pointercancel", onPointerUp, passive);
    on(el, "keydown", cancel);
  }

  /**
   * A touch drag or its momentum is in flight: the user's scroll events are
   * still arriving (lastScrollAt is only set for those, and at touchend).
   */
  touchScrolling(): boolean {
    return this.#touching || now() - this.#lastScrollAt < SCROLL_REST_MS;
  }

  /** How long background measuring should wait: while the user scrolls, and after a scrollTop write. */
  measureDelay(): number {
    if (this.#touching || now() - this.#lastScrollAt < MEASURE_REST_MS) return MEASURE_REST_MS;
    return Math.max(0, this.#wroteAt + SCROLL_WRITE_SETTLE_MS - now());
  }

  /**
   * Applies the virtualizer's scroll position. If the range moved, the DOM is
   * out of date (spacer sizes), so re-render first and restore after it.
   */
  restore(mode: RestoreMode = "auto"): void {
    const el = this.#el, v = this.#v;
    if (this.#disposed) return;
    this.#markPinned();
    if (!sameRange(v.range(), this.#hooks.rendered())) {
      if (mode === "smooth") this.#smoothPending = true;
      this.#hooks.rerender();
      return;
    }
    const f = this.#follow;
    // The user's finger (or its momentum, or a scrollbar drag) is moving
    // the list while it is still pinned: following the bottom now would
    // fight their scroll and swallow it (S11). Their scroll decides whether
    // the list stays pinned; once it rests, the list catches up.
    if (mode !== "snap" && v.stickToBottom && (this.touchScrolling() || this.#pointerDown)) {
      this.#stopFollow(false);
      return;
    }
    const top = v.scrollTopToRestore();
    if (v.stickToBottom && this.#dev === 0 && (mode === "smooth" || (mode === "auto" && f.active)) && !reducedMotion()) {
      const delta = top - el.scrollTop;
      if (delta <= 0.75) return;
      // Far away (sent while scrolled up, "jump to latest"): jump close, ease the rest.
      if (delta > el.clientHeight) el.scrollTop = top - Math.min(el.clientHeight / 2, 240);
      if (!f.active) {
        f.active = true;
        f.raf = requestAnimationFrame(this.#followTick);
      }
      return;
    }
    this.#stopFollow(false);
    // Mid-fling: shift the content, not the scroll position.
    if (mode !== "snap" && !v.stickToBottom && this.touchScrolling()) {
      const delta = top - (el.scrollTop + this.#dev);
      if (Math.abs(delta) >= 0.5) {
        this.#dev += delta;
        this.#applyDev();
        // Fold it in once the scroll comes to rest.
        this.settleLater();
      }
      return;
    }
    if (this.#dev !== 0) {
      this.#dev = 0;
      this.#applyDev();
    }
    if (Math.abs(el.scrollTop - top) >= 1) {
      el.scrollTop = top;
      this.#wroteAt = now();
    }
  }

  /** After a render: restore, easing if the list grew at its end (or a smooth restore waited for it). */
  afterRender(grewAtEnd: boolean): void {
    const smooth = grewAtEnd || this.#smoothPending;
    this.#smoothPending = false;
    this.restore(smooth ? "smooth" : "auto");
  }

  /** The scroller's own size changed: the virtualizer now has its new clientHeight. */
  noteViewport(): void {
    this.#clientH = this.#el.clientHeight;
  }

  /**
   * After rows or the viewport resized. Eases only for a growing last message
   * (a reply streaming in). The keyboard opening, a resize re-wrapping rows,
   * or rows above changing snap: easing those reads as the content bobbing.
   */
  afterResize(viewportChanged: boolean, rewrapping: boolean, lastGrew: boolean): void {
    // Re-wrapped rows can leave the anchor out of view (a rotation): anchor
    // on the row now at the bottom, which stays where it is.
    if (viewportChanged || rewrapping) this.#v.keepAnchorInView();
    // Mid-fling (the keyboard's late viewport resize after a flick closed
    // it) a scrollTop write is overwritten by the momentum on the next
    // frame: absorb the change as a deviation instead ("auto").
    const snap = (viewportChanged || rewrapping) && !this.touchScrolling();
    this.restore(snap ? "snap" : lastGrew ? "smooth" : "auto");
  }

  onScroll(): void {
    const el = this.#el, v = this.#v;
    // Our own follow writes: the virtualizer already sits at the target.
    if (this.#follow.active || this.#disposed) return;
    const t = now();
    // The scroller resized (the keyboard closing on a tap outside, a
    // rotation) and the browser clamped scrollTop before the ResizeObserver
    // ran: that is layout even with a finger down, and must not unpin.
    if (this.#clientH !== 0 && el.clientHeight !== this.#clientH) {
      if (this.touchScrolling()) {
        // Mid-fling (the keyboard's late resize after a flick closed it):
        // this is still the user's momentum, and its later events must stay
        // theirs. A scrollTop write now would be overwritten by it.
        this.#userUntil = Math.max(this.#userUntil, t + MOMENTUM_GAP_MS);
        this.#lastScrollAt = t;
        this.restore("auto");
      } else {
        this.restore("snap");
      }
      return;
    }
    if (!(this.#touching || this.#pointerDown || t < this.#userUntil)) {
      // Not the user: the browser clamped or re-laid out (a resize, content
      // re-wrapping). Put the list back where it belongs instead of treating
      // this as a scroll, which would unpin it from the bottom.
      this.restore("snap");
      return;
    }
    // Momentum keeps firing scroll events after the input ends.
    this.#userUntil = Math.max(this.#userUntil, t + MOMENTUM_GAP_MS);
    this.#lastScrollAt = t;
    v.onScroll(el.scrollTop + this.#dev);
    this.#markPinned();
    if (this.#dev !== 0 || v.stickToBottom) this.settleLater();
    if (!sameRange(v.range(), this.#hooks.rendered())) this.#hooks.rerender();
    this.#hooks.away(!v.isAtBottom(AWAY_PX));
    this.#hooks.scrolled?.();
  }

  /** "Jump to latest": pin to the bottom and ease there. */
  jumpToLatest(): void {
    this.#hooks.away(false);
    if (this.#dev !== 0) this.restore("snap");
    this.#v.pinToBottom();
    this.restore("smooth");
  }

  /** "Jump to chat": bring row i into view just under the header. */
  jumpTo(i: number): void {
    const el = this.#el, v = this.#v;
    this.#stopFollow(false);
    if (this.#dev !== 0) this.restore("snap");
    v.setAnchor(v.idAt(i), v.heightOf(i) + JUMP_TOP_PX - el.clientHeight);
    this.#hooks.away(!v.isAtBottom(AWAY_PX));
    this.restore("snap");
  }

  /** Once the scroll comes to rest: fold a deviation into scrollTop, or catch up with the bottom. */
  settleLater(): void {
    clearTimeout(this.#restTimer);
    this.#restTimer = setTimeout(() => {
      if (this.#touching) return;
      if (this.#dev !== 0) this.restore("snap"); // fold the deviation into scrollTop
      else if (this.#v.stickToBottom) this.restore("smooth"); // catch up with growth held back while scrolling
    }, SCROLL_REST_MS);
  }

  dispose(): void {
    for (const off of this.#off) off();
    this.#off.length = 0;
    clearTimeout(this.#restTimer);
    this.#stopFollow(false);
    this.#disposed = true;
  }

  /**
   * Tells the pinned hook while the list sticks to the bottom (also while
   * easing to it). The scroller's data-pinned="1" mirrors it for QA metrics
   * only, to tell following new content from a jump.
   */
  #markPinned(): void {
    const p = this.#v.stickToBottom ? "1" : "0";
    if (this.#el.dataset.pinned === p) return;
    this.#el.dataset.pinned = p;
    this.#hooks.pinned?.(p === "1");
  }

  #applyDev(): void {
    this.#hooks.content.style.transform = this.#dev ? `translate3d(0, ${-this.#dev}px, 0)` : "";
  }

  #stopFollow(snapToTarget: boolean): void {
    const f = this.#follow;
    if (!f.active) return;
    f.active = false;
    f.last = 0;
    if (f.raf) cancelAnimationFrame(f.raf);
    f.raf = 0;
    // Land exactly on the bottom, so the scroll event that follows keeps the
    // list pinned (a tap mid-follow must not unpin it).
    if (snapToTarget && this.#v.stickToBottom) this.#el.scrollTop = this.#v.scrollTopToRestore();
  }

  #followTick = (t: number): void => {
    const f = this.#follow;
    f.raf = 0;
    if (!f.active || this.#disposed) return;
    if (!this.#v.stickToBottom) {
      f.active = false;
      return;
    }
    const el = this.#el;
    const target = this.#v.scrollTopToRestore();
    const cur = el.scrollTop;
    const dt = f.last ? Math.min(64, t - f.last) : 1000 / 60;
    f.last = t;
    let next = cur + (target - cur) * (1 - Math.exp(-dt / FOLLOW_TAU_MS));
    // WebKit keeps scrollTop in whole px: a step under 1 px is truncated
    // away and the ease never arrives (S5: it stalled 2-4 px short of the
    // bottom). Land on the target instead.
    if (Math.abs(target - next) < 0.75 || Math.abs(next - cur) < 1) next = target;
    el.scrollTop = next;
    if (next === target || Math.abs(el.scrollTop - target) < 0.75) {
      f.active = false;
      f.last = 0;
    } else {
      f.raf = requestAnimationFrame(this.#followTick);
    }
  };
}
