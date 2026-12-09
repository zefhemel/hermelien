// Measured row heights, remembered across launches per chat (by chat key) and list width,
// so a returning launch has exact heights (and an exact scrollbar) from the
// first frame. Storage is injected (IndexedDB meta rows in the app, nothing in
// tests).

import { rowKey, type Item } from "./timeline";

/** A height record's key: one per agent (see keyOf). */
export type HeightKey = `heights:${string}`;

export interface HeightStore {
  get(key: HeightKey): Promise<Record<string, number> | undefined>;
  set(key: HeightKey, value: Record<string, number>): Promise<void>;
}

/** Cap per agent and width, newest kept. */
export const MAX_ENTRIES = 3000;
const SAVE_DELAY_MS = 1500;

let store: HeightStore | null = null;

export function setHeightStore(s: HeightStore | null): void {
  store = s;
}

// One record per agent, for the latest width only: resizing a desktop window
// must not leave a trail of per-pixel records behind.
// Bump LAYOUT when bubble CSS changes, so heights measured under the old layout are dropped.
const LAYOUT = 2;
const keyOf = (agentId: string): HeightKey => `heights:v${LAYOUT}:${agentId}`;
const WIDTH_KEY = "__width";

export async function loadHeights(agentId: string, width: number): Promise<Map<string, number>> {
  if (!store || !(width > 0)) return new Map();
  try {
    const rec = await store.get(keyOf(agentId));
    if (!rec || rec[WIDTH_KEY] !== Math.round(width)) return new Map();
    return new Map(Object.entries(rec).filter(([k, h]) => k !== WIDTH_KEY && h > 0));
  } catch {
    return new Map();
  }
}

const timers = new Map<string, ReturnType<typeof setTimeout>>();

/**
 * Saves (debounced) the heights of the given rows, in list order. The typing
 * placeholder is left out: it is transient.
 */
export function saveHeights(agentId: string, width: number, rows: readonly Item[], heights: ReadonlyMap<string, number>): void {
  if (!store || !(width > 0)) return;
  const key = keyOf(agentId);
  clearTimeout(timers.get(key));
  timers.set(
    key,
    setTimeout(() => {
      timers.delete(key);
      const rec: Record<string, number> = { [WIDTH_KEY]: Math.round(width) };
      const from = Math.max(0, rows.length - MAX_ENTRIES);
      for (let i = from; i < rows.length; i++) {
        if (rows[i].kind === "typing") continue;
        const id = rowKey(rows[i]);
        const h = heights.get(id);
        if (h !== undefined) rec[id] = Math.round(h * 10) / 10;
      }
      void store?.set(key, rec).catch(() => {});
    }, SAVE_DELAY_MS),
  );
}
