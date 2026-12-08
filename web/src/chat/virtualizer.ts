// Bottom-anchored, variable-height list virtualizer. Pure TS, no DOM.
//
// Positions come from prefix sums over each item's measured height (or its
// estimate until measured). The scroll position is described by an *anchor*:
// the item crossing the viewport bottom, plus how far that item's bottom edge
// sits below the viewport bottom. User scrolls (`onScroll`) set the anchor.
// Everything else (a measurement, a prepend, a new item, a viewport resize)
// keeps the anchor and moves scrollTop instead:
//
//   scrollTop = top(anchor) + h(anchor) - offsetFromViewportBottom - viewport
//
// While the user is at the bottom (`stickToBottom`), scrollTop is instead
// `totalHeight - viewport`, so growth at the end and a shrinking viewport (the
// keyboard opening) keep the last message pinned to the bottom edge.

export interface Range {
  /** First rendered index. */
  start: number;
  /** One past the last rendered index. */
  end: number;
  /** Height of the spacer above the rendered items. */
  padTop: number;
  /** Height of the spacer below the rendered items. */
  padBottom: number;
}

export interface Anchor {
  index: number;
  offsetFromViewportBottom: number;
}

export interface VirtualizerOptions {
  estimate: (i: number) => number;
  overscanPx: number;
}

const STICK_THRESHOLD_PX = 24;

export class Virtualizer {
  private readonly estimate: (i: number) => number;
  private readonly overscanPx: number;
  /** Measured heights; NaN means "not measured yet, use the estimate". */
  private measured: number[] = [];
  /** tops[i] = top of item i; tops[n] = total height. Rebuilt lazily. */
  private tops = new Float64Array(1);
  private topsDirty = false;
  private viewport = 0;
  private scrollTop = 0;
  private anchorIndex = -1;
  private anchorOffset = 0;
  /** True while the user is at the bottom; the list then stays pinned there. */
  stickToBottom = true;
  private batchDepth = 0;
  private settlePending = false;

  constructor(opts: VirtualizerOptions) {
    this.estimate = opts.estimate;
    this.overscanPx = Math.max(0, opts.overscanPx);
  }

  get count(): number {
    return this.measured.length;
  }

  /**
   * Sets the item count. `prepended` items were added before the existing ones
   * (history paging); their positions shift and the anchor follows its item.
   * Without it, items are added or removed at the end.
   */
  setCount(n: number, opts?: { prepended?: number }): void {
    n = Math.max(0, Math.floor(n));
    const pre = Math.max(0, Math.min(n, Math.floor(opts?.prepended ?? 0)));
    const old = this.measured;
    const next = new Array<number>(n).fill(NaN);
    for (let i = 0; i + pre < n && i < old.length; i++) next[i + pre] = old[i];
    this.measured = next;
    if (this.anchorIndex >= 0) this.anchorIndex += pre;
    if (this.anchorIndex >= n) {
      // The anchored item is gone: fall back to the last item's bottom edge.
      this.anchorIndex = n - 1;
      this.anchorOffset = 0;
    }
    this.topsDirty = true;
    this.settle();
  }

  /**
   * Records an item's rendered height. `grewAtEnd`: the item changed at its
   * end (a reply streaming in), so if it is the anchor, its top stays put and
   * the new text appears below the viewport. Otherwise (a re-wrap) the
   * anchor's bottom edge keeps its distance from the viewport bottom.
   */
  setMeasured(i: number, h: number, opts?: { grewAtEnd?: boolean }): void {
    if (i < 0 || i >= this.measured.length || !(h >= 0)) return;
    if (this.measured[i] === h) return;
    if (opts?.grewAtEnd && i === this.anchorIndex && !this.stickToBottom) {
      this.anchorOffset += h - this.heightOf(i);
    }
    this.measured[i] = h;
    this.topsDirty = true;
    this.settle();
  }

  /** Forgets an item's measurement, so its estimate is used again. */
  clearMeasured(i: number): void {
    if (i < 0 || i >= this.measured.length || Number.isNaN(this.measured[i])) return;
    this.measured[i] = NaN;
    this.topsDirty = true;
    this.settle();
  }

  /** Runs several updates, re-anchoring once at the end instead of after each. */
  batch(fn: () => void): void {
    this.batchDepth++;
    try {
      fn();
    } finally {
      if (--this.batchDepth === 0 && this.settlePending) {
        this.settlePending = false;
        this.settle();
      }
    }
  }

  /** Sets the scroll container's client height. */
  setViewport(height: number): void {
    height = Math.max(0, height);
    if (height === this.viewport) return;
    this.viewport = height;
    this.settle();
  }

  /** Records a scroll position the user (or the browser) produced. Re-anchors. */
  onScroll(scrollTop: number): void {
    this.scrollTop = Math.max(0, scrollTop);
    this.stickToBottom =
      this.scrollTop + this.viewport >= this.totalHeight() - STICK_THRESHOLD_PX;
    this.captureAnchor();
  }

  /** Top offset of item i (i === count gives the total height). */
  offsetOf(i: number): number {
    this.ensureTops();
    return this.tops[Math.max(0, Math.min(i, this.measured.length))];
  }

  heightOf(i: number): number {
    const m = this.measured[i];
    return Number.isNaN(m) ? Math.max(0, this.estimate(i)) : m;
  }

  totalHeight(): number {
    return this.offsetOf(this.measured.length);
  }

  /** Items to render for the current (restored) scroll position, with spacer sizes. */
  range(): Range {
    const n = this.measured.length;
    if (n === 0) return { start: 0, end: 0, padTop: 0, padBottom: 0 };
    this.ensureTops();
    const st = this.scrollTop;
    const lo = st - this.overscanPx;
    const hi = st + this.viewport + this.overscanPx;
    // First item whose bottom is below `lo`.
    const start = Math.max(0, Math.min(n - 1, this.firstTopAbove(lo) - 1));
    // First item whose top is at or below `hi`.
    let end = this.firstTopAtLeast(hi);
    if (end <= start) end = start + 1;
    end = Math.min(n, end);
    const total = this.tops[n];
    return { start, end, padTop: this.tops[start], padBottom: total - this.tops[end] };
  }

  /**
   * Scrolls so that item `index` sits `offsetFromViewportBottom` px below the
   * viewport bottom (a position saved before an update reload). Ignored when
   * the item does not exist.
   */
  setAnchor(index: number, offsetFromViewportBottom: number): void {
    if (!Number.isInteger(index) || index < 0 || index >= this.measured.length) return;
    if (!Number.isFinite(offsetFromViewportBottom)) return;
    this.anchorIndex = index;
    this.anchorOffset = offsetFromViewportBottom;
    this.stickToBottom = false;
    this.settle();
  }

  anchor(): Anchor {
    return { index: this.anchorIndex, offsetFromViewportBottom: this.anchorOffset };
  }

  /** The scrollTop that keeps the anchor fixed (or the bottom pinned) after changes. */
  scrollTopToRestore(): number {
    const max = Math.max(0, this.totalHeight() - this.viewport);
    if (this.stickToBottom || this.anchorIndex < 0) return max;
    const i = this.anchorIndex;
    const st = this.offsetOf(i) + this.heightOf(i) - this.anchorOffset - this.viewport;
    return Math.max(0, Math.min(max, st));
  }

  /** The estimate function's answers changed (better calibration, new width). */
  estimatesChanged(): void {
    this.topsDirty = true;
    this.settle();
  }

  /**
   * After a resize re-wrapped the rows (a rotation): if the anchor no longer
   * crosses the viewport bottom (it shrank and now sits wholly below it, or
   * grew past it), anchor on the item that does, at the current position. The
   * row the user now sees at the bottom is the one later resizes keep in
   * place; otherwise rotating back restores a row they could not see, and
   * what they did see moves.
   */
  keepAnchorInView(): void {
    if (this.batchDepth > 0 || this.stickToBottom || this.anchorIndex < 0) return;
    const off = this.anchorOffset;
    if (off >= 0 && off < this.heightOf(this.anchorIndex)) return;
    this.scrollTop = this.scrollTopToRestore();
    this.captureAnchor();
  }

  /** Whether item i has a real measurement. */
  isMeasured(i: number): boolean {
    return i >= 0 && i < this.measured.length && !Number.isNaN(this.measured[i]);
  }

  /** Pins the list to the bottom again (the user sent a message, or tapped "jump to latest"). */
  pinToBottom(): void {
    this.stickToBottom = true;
    this.anchorIndex = -1;
    this.settle();
  }

  isAtBottom(thresholdPx = STICK_THRESHOLD_PX): boolean {
    return this.scrollTop + this.viewport >= this.totalHeight() - thresholdPx;
  }

  // ---- internals ----------------------------------------------------------

  /** After a layout change: move scrollTop to keep the anchor, then re-derive it. */
  private settle(): void {
    if (this.batchDepth > 0) {
      this.settlePending = true;
      return;
    }
    this.scrollTop = this.scrollTopToRestore();
    if (this.stickToBottom || this.anchorIndex < 0) this.captureAnchor();
  }

  private captureAnchor(): void {
    const n = this.measured.length;
    if (n === 0) {
      this.anchorIndex = -1;
      this.anchorOffset = 0;
      return;
    }
    this.ensureTops();
    const y = this.scrollTop + this.viewport;
    // Item containing y: last item whose top is <= y.
    const i = Math.max(0, Math.min(n - 1, this.firstTopAbove(y) - 1));
    this.anchorIndex = i;
    this.anchorOffset = this.tops[i] + this.heightOf(i) - y;
  }

  private ensureTops(): void {
    const n = this.measured.length;
    if (!this.topsDirty && this.tops.length === n + 1) return;
    if (this.tops.length !== n + 1) this.tops = new Float64Array(n + 1);
    let acc = 0;
    for (let i = 0; i < n; i++) {
      this.tops[i] = acc;
      acc += this.heightOf(i);
    }
    this.tops[n] = acc;
    this.topsDirty = false;
  }

  /** Smallest i in [0, n] with tops[i] > y (n + 1 if none). */
  private firstTopAbove(y: number): number {
    let lo = 0;
    let hi = this.measured.length + 1;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (this.tops[mid] > y) hi = mid;
      else lo = mid + 1;
    }
    return lo;
  }

  /** Smallest i in [0, n] with tops[i] >= y (n + 1 if none). */
  private firstTopAtLeast(y: number): number {
    let lo = 0;
    let hi = this.measured.length + 1;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (this.tops[mid] >= y) hi = mid;
      else lo = mid + 1;
    }
    return lo;
  }
}
