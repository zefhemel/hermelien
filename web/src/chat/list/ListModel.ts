// One agent's list rows and their heights: the virtualizer, kept in step with
// the timeline (sync), fed measured heights (recordHeight) and estimates
// (calibrated against those measurements), keyed by the list's width, and
// remembered per agent and width in the height cache.

import { Calibration, estimateItem } from "../estimate";
import { loadHeights, saveHeights } from "../heightCache";
import { calibrationKey, growsAtEnd, rowKey, type Item } from "../timeline";
import { Virtualizer, type Range } from "../virtualizer";
import { takeRestoredAnchor, type SavedAnchor } from "./savedAnchor";

const OVERSCAN_PX = 1000;
const NO_ITEMS: Item[] = [];

/**
 * Estimates by row object and width. Rows are immutable (a changed message is
 * a new object), so this stays valid; without it every list change
 * re-estimated every row's text (O(total text) per update: a long task with
 * thousands of messages, e.g. on each event of a streaming reply).
 */
const estimates = new WeakMap<Item, { w: number; h: number }>();

export const sameRange = (a: Range, b: Range) =>
  a.start === b.start && a.end === b.end && a.padTop === b.padTop && a.padBottom === b.padBottom;

export class ListModel {
  /** The chat shown (its key): the height cache and a restored scroll position are per chat. */
  readonly chat: string;
  readonly v: Virtualizer;
  /** The rows the virtualizer's items were last synced to. */
  items: Item[] = NO_ITEMS;
  /** Range of the last render, to know when a re-render is needed. */
  rendered: Range = { start: 0, end: 0, padTop: 0, padBottom: 0 };
  /** The last sync changed the last row: a new one, or a reply streaming in (not a first load, prepend or insert above it). */
  grewAtEnd = false;
  /** Content width of the list (px); estimates and the height cache depend on it. */
  width = 0;
  /** Width key of the height cache (the scroller's clientWidth). */
  cacheWidth = 0;
  /** When the width last changed: row resizes then are re-wrapping, not new content. */
  widthChangedAt = 0;
  readonly #calib = new Calibration();
  /** A saved scroll position to restore once its message is in the list. */
  #pendingAnchor: SavedAnchor | null;

  constructor(chat: string) {
    this.chat = chat;
    this.#pendingAnchor = takeRestoredAnchor(chat);
    this.v = new Virtualizer({ estimate: (i) => this.#estimate(i), overscanPx: OVERSCAN_PX });
  }

  #rawEstimate(m: Item): number {
    const w = this.width > 0 ? this.width : 360;
    const hit = estimates.get(m);
    if (hit && hit.w === w) return hit.h;
    const h = estimateItem(m, w);
    estimates.set(m, { w, h });
    return h;
  }

  #estimate(i: number): number {
    const m = this.items[i];
    return m ? this.#rawEstimate(m) * this.#calib.factor(calibrationKey(m)) : 60;
  }

  /** Brings the virtualizer in step with a new row list. */
  sync(list: Item[]): void {
    if (list === this.items) return;
    const old = this.items;
    this.items = list;
    const v = this.v;
    // The user just sent from here: bring them back to the bottom to see it.
    const known = new Set(old.map(rowKey));
    const sentNow = list.some(
      (m) => m.kind === "message" && m.msg.role === "user" && m.msg.state === "sending" && !known.has(m.msg.id),
    );
    v.batch(() => {
      v.setItems(list.map(rowKey));
      if (sentNow && old.length > 0) v.pinToBottom();
    });
    // Grew at the end only if the last row changed: a new last row, or the
    // last message changed (a reply streaming in; a message's row is one
    // object per message object). Not a first load, older rows prepended,
    // or rows coming in between (a history page merged at launch): easing
    // to the bottom then reads as the list bouncing.
    const was = old[old.length - 1];
    this.grewAtEnd = !!was && was !== list[list.length - 1];
    // Restore the position saved before an update reload, once the cache is in.
    const a = this.#pendingAnchor;
    if (a && list.length > 0) {
      this.#pendingAnchor = null;
      v.setAnchor(a.id, a.offset);
    }
  }

  recordHeight(id: string, h: number): void {
    const m = this.items[this.v.indexOf(id)] as Item | undefined;
    // A row still growing is not its final height: no calibration from it.
    if (m && !this.v.heights().has(id) && !growsAtEnd(m)) {
      if (this.#calib.observe(calibrationKey(m), this.#rawEstimate(m), h)) this.v.estimatesChanged();
    }
    // A reply streaming in grows at its end: if the user has scrolled up into
    // it, its top (what they are reading) stays put (S11).
    this.v.setMeasured(id, h, { grewAtEnd: !!m && growsAtEnd(m) });
  }

  /**
   * The list's widths changed (rotation, resize, first layout): re-keys
   * estimates and drops heights measured at the old width. False when
   * nothing changed.
   */
  setWidth(clientWidth: number, contentWidth: number, now: number): boolean {
    if (contentWidth === this.width && clientWidth === this.cacheWidth) return false;
    const hadWidth = this.width > 0;
    this.width = contentWidth;
    this.widthChangedAt = now;
    this.cacheWidth = clientWidth;
    this.v.batch(() => {
      // Off-screen heights are for the old width; on-screen rows re-measure themselves.
      if (hadWidth) this.v.clearHeights();
      this.v.estimatesChanged();
    });
    return true;
  }

  /** Loads the height cache for the current width; resolves true if it added heights. */
  async loadCached(): Promise<boolean> {
    const width = this.cacheWidth;
    const cached = await loadHeights(this.chat, width);
    if (this.cacheWidth !== width || cached.size === 0) return false;
    this.v.batch(() => {
      const known = this.v.heights();
      for (const [id, h] of cached) if (!known.has(id)) this.v.setMeasured(id, h);
    });
    return true;
  }

  persist(): void {
    saveHeights(this.chat, this.cacheWidth, this.items, this.v.heights());
  }
}
