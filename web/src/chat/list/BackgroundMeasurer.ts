// Background measuring: while idle, lays out unmeasured rows off-screen in
// small slices, nearest the viewport first (upward first), so real heights are
// known before the user scrolls to them and the scrollbar settles. It pauses
// while the user scrolls and after each scrollTop write (ScrollController's
// measureDelay).

import { Fragment, h, render } from "preact";
import { cardModule } from "../lazyCards";
import { rowKey, settled, type Item } from "../timeline";
import type { ListModel } from "./ListModel";
import { ListRow } from "./ListRow";
import type { ScrollController } from "./ScrollController";

/** Per-slice time budget, and rows laid out per batch. */
const MEASURE_SLICE_MS = 8;
const MEASURE_BATCH = 12;

const now = () => performance.now();

export interface BackgroundMeasurer {
  /** Measures a slice after `delay` ms (default 120), unless one is already scheduled. */
  schedule(delay?: number): void;
  dispose(): void;
}

/** Measures `model`'s rows in `box`; `measured` runs after a slice measured rows (restore, persist). */
export function backgroundMeasurer(
  box: HTMLElement,
  model: ListModel,
  scroll: ScrollController,
  measured: () => void,
): BackgroundMeasurer {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;

  /** Lays out and measures batches for up to MEASURE_SLICE_MS; returns how many rows. */
  const slice = (): number => {
    const t0 = now();
    let did = 0;
    while (now() - t0 < MEASURE_SLICE_MS) {
      const batch = nextUnmeasured(model, MEASURE_BATCH);
      if (batch.length === 0) break;
      render(h(Fragment, null, batch.map((m) => h(ListRow, { key: rowKey(m), m }))), box);
      const rows = box.querySelectorAll<HTMLElement>(":scope > [data-id]");
      model.v.batch(() => {
        for (const row of rows) model.recordHeight(row.dataset.id!, row.getBoundingClientRect().height);
      });
      render(null, box);
      did += batch.length;
    }
    return did;
  };

  const schedule = (delay = 120): void => {
    if (timer !== undefined || disposed) return;
    timer = setTimeout(() => {
      timer = undefined;
      if (disposed) return;
      const wait = scroll.measureDelay();
      if (wait > 0) schedule(wait);
      else if (slice() > 0) {
        measured();
        schedule(0);
      }
    }, delay);
  };

  return {
    schedule,
    dispose() {
      disposed = true;
      clearTimeout(timer);
      timer = undefined;
    },
  };
}

/** Up to `n` unmeasured, settled rows nearest the rendered range, older ones first. */
export function nextUnmeasured(model: ListModel, n: number): Item[] {
  const { items, v, rendered } = model;
  const out: Item[] = [];
  const ok = (i: number) => {
    const m = items[i];
    return (
      !!m &&
      !v.isMeasured(i) &&
      settled(m) &&
      // A card's placeholder isn't its height.
      !((m.kind === "prompt" || m.kind === "task") && !cardModule.value)
    );
  };
  let up = rendered.start - 1;
  let down = rendered.end;
  while (out.length < n && (up >= 0 || down < items.length)) {
    // Two upward for each downward: users mostly scroll back in time.
    for (let k = 0; k < 2 && up >= 0 && out.length < n; k++, up--) if (ok(up)) out.push(items[up]);
    if (down < items.length && out.length < n) {
      if (ok(down)) out.push(items[down]);
      down++;
    }
  }
  return out;
}
