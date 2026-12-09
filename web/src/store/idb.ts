// A small stand-in for the `idb` package's openDB, with the same API for what
// db.ts uses: requests are promises, a transaction has `done` and `store`, a
// cursor's continue() resolves to the next cursor (or null), and the
// database has the get/getAll/getAllKeys/put shortcuts that run in a
// transaction of their own. `idb` itself (its types)
// stays the contract; this keeps its weight out of the first-screen budget.

import type { DBSchema, IDBPDatabase, OpenDBCallbacks } from "idb";

const SHORTCUTS = ["get", "getAll", "getAllKeys", "put"];

/** Each transaction's completion (resolves on complete, rejects on error or abort). */
const doneOf = new WeakMap<IDBTransaction, Promise<void>>();
/** The request a cursor came from (continue() fires it again). */
const requestOf = new WeakMap<IDBCursor, IDBRequest>();

function promised<T>(r: IDBRequest<T>): Promise<T> {
  return new Promise<any>((resolve, reject) => {
    r.onsuccess = () => {
      if (r.result instanceof IDBCursor) requestOf.set(r.result, r);
      resolve(wrap(r.result) as T);
    };
    r.onerror = () => reject(r.error);
  });
}

/* eslint-disable @typescript-eslint/no-explicit-any */
const handler: ProxyHandler<any> = {
  get(target, prop) {
    if (target instanceof IDBTransaction) {
      if (prop === "done") return doneOf.get(target);
      // Only used on single-store transactions (idb's is undefined on others).
      if (prop === "store") return wrap(target.objectStore(target.objectStoreNames[0]));
    }
    if (target instanceof IDBCursor && prop === "continue") {
      return (key?: IDBValidKey) => {
        target.continue(key);
        return promised(requestOf.get(target)!);
      };
    }
    if (target instanceof IDBDatabase && SHORTCUTS.includes(prop as string)) {
      return async (name: string, ...args: unknown[]) => {
        const write = prop === "put";
        const tx = wrap(target.transaction(name, write ? "readwrite" : "readonly"));
        return (await Promise.all([tx.store[prop](...args), write && tx.done]))[0];
      };
    }
    const v = target[prop];
    return typeof v === "function" ? (...args: unknown[]) => wrap(v.apply(target, args)) : wrap(v);
  },
};

function wrap(v: any): any {
  if (v instanceof IDBRequest) return promised(v);
  if (v instanceof IDBTransaction && !doneOf.has(v)) {
    const done = new Promise<void>((resolve, reject) => {
      const fail = () => reject(v.error || new DOMException("AbortError", "AbortError"));
      v.addEventListener("complete", () => resolve());
      v.addEventListener("error", fail);
      v.addEventListener("abort", fail);
    });
    doneOf.set(v, done);
  }
  return v instanceof IDBDatabase ||
    v instanceof IDBTransaction ||
    v instanceof IDBObjectStore ||
    v instanceof IDBIndex ||
    v instanceof IDBCursor
    ? new Proxy(v, handler)
    : v;
}

/**
 * Opens (and if needed upgrades) a database, as idb's openDB. Unlike idb's,
 * it never waits on a connection that blocks it (another tab holding an
 * older version open, which no build closes on versionchange): it rejects
 * at once (the app then runs without a cache), and the open, should it
 * complete later, closes.
 */
export function openDB<S extends DBSchema>(
  name: string,
  version: number,
  { upgrade }: Pick<OpenDBCallbacks<S>, "upgrade">,
): Promise<IDBPDatabase<S>> {
  const r = indexedDB.open(name, version);
  if (upgrade) {
    r.onupgradeneeded = (e) => upgrade(wrap(r.result), e.oldVersion, e.newVersion, wrap(r.transaction), e);
  }
  const opened = promised(r);
  return new Promise<any>((resolve, reject) => {
    opened.then(resolve, reject);
    r.onblocked = (e) => {
      r.onsuccess = () => r.result.close();
      reject(e);
    };
  });
}
/* eslint-enable @typescript-eslint/no-explicit-any */
