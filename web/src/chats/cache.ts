// The menu chunk's own handle on the IndexedDB cache (main.tsx keeps its
// own): for meta rows (menuPinned, viewed, lastAgent) and loading a chat's
// cached messages on a switch. Null without IndexedDB.

import { openDB, type DB } from "../store/db";

let db: Promise<DB | null> | undefined;

export const cacheDB = (): Promise<DB | null> => (db ??= openDB().catch(() => null));

/** For tests: open the cache again next time. */
export function resetCacheDB(): void {
  void db?.then((d) => d?.close());
  db = undefined;
}
