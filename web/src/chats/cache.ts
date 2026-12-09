// The menu chunk's meta rows (viewed, lastAgent, drafts), in the cache main.tsx
// opened (store/db.ts `cache`): no connection of its own. Without IndexedDB,
// reads find nothing and writes are dropped.

import { cache, type Meta, type MetaKey } from "../store/db";

export async function readMeta<K extends MetaKey>(k: K): Promise<Meta[K] | undefined> {
  try {
    return (await cache?.get("meta", k))?.v as Meta[K] | undefined;
  } catch {
    return undefined;
  }
}

export function writeMeta<K extends MetaKey>(k: K, v: Meta[K]): void {
  cache?.put("meta", { k, v }).catch(() => {});
}
