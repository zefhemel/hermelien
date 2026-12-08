// Measured row heights, remembered across launches per agent and list width,
// so a returning launch has exact heights (and an exact scrollbar) from the
// first frame. Storage is injected (IndexedDB meta rows in the app, nothing in
// tests).

export interface HeightStore {
  get(key: string): Promise<Record<string, number> | undefined>;
  set(key: string, value: Record<string, number>): Promise<void>;
}

/** Cap per agent and width, newest kept. */
export const MAX_ENTRIES = 3000;
const SAVE_DELAY_MS = 1500;

let store: HeightStore | null = null;

export function setHeightStore(s: HeightStore | null): void {
  store = s;
}

const keyOf = (agentId: string, width: number) => `heights:${agentId}:${Math.round(width)}`;

export async function loadHeights(agentId: string, width: number): Promise<Map<string, number>> {
  if (!store || !(width > 0)) return new Map();
  try {
    const rec = await store.get(keyOf(agentId, width));
    return new Map(rec ? Object.entries(rec).filter(([, h]) => h > 0) : []);
  } catch {
    return new Map();
  }
}

const timers = new Map<string, ReturnType<typeof setTimeout>>();

/** Saves (debounced) the heights of the given ids, in list order. */
export function saveHeights(agentId: string, width: number, ids: string[], heights: Map<string, number>): void {
  if (!store || !(width > 0)) return;
  const key = keyOf(agentId, width);
  clearTimeout(timers.get(key));
  timers.set(
    key,
    setTimeout(() => {
      timers.delete(key);
      const rec: Record<string, number> = {};
      const from = Math.max(0, ids.length - MAX_ENTRIES);
      for (let i = from; i < ids.length; i++) {
        const h = heights.get(ids[i]);
        if (h !== undefined && !ids[i].startsWith("typing:")) rec[ids[i]] = Math.round(h * 10) / 10;
      }
      void store?.set(key, rec).catch(() => {});
    }, SAVE_DELAY_MS),
  );
}
