import "fake-indexeddb/auto";
import type { DBSchema, IDBPDatabase } from "idb";
import { afterEach, describe, expect, it } from "vitest";
import { openDB } from "./idb";

interface TestDB extends DBSchema {
  rows: { key: string; value: { id: string; n: number }; indexes: { byN: number } };
  other: { key: string; value: { id: string } };
}

let name = "";
let db: IDBPDatabase<TestDB> | undefined;
let seq = 0;

async function open(): Promise<IDBPDatabase<TestDB>> {
  name = `idb-shim-${++seq}`;
  db = await openDB<TestDB>(name, 1, {
    upgrade(d, oldVersion) {
      expect(oldVersion).toBe(0);
      d.createObjectStore("rows", { keyPath: "id" }).createIndex("byN", "n");
      d.createObjectStore("other", { keyPath: "id" });
    },
  });
  return db;
}

afterEach(() => {
  db?.close();
  db = undefined;
  indexedDB.deleteDatabase(name);
});

describe("idb stand-in", () => {
  it("runs the upgrade and has the get/getAll/getAllKeys/put shortcuts", async () => {
    const d = await open();
    await d.put("rows", { id: "b", n: 2 });
    await d.put("rows", { id: "a", n: 1 });
    expect(await d.get("rows", "a")).toEqual({ id: "a", n: 1 });
    expect(await d.get("rows", "zzz")).toBeUndefined();
    expect(await d.getAll("rows")).toEqual([
      { id: "a", n: 1 },
      { id: "b", n: 2 },
    ]);
    expect(await d.getAllKeys("rows")).toEqual(["a", "b"]);
  });

  it("walks a cursor to its end, through stores, indexes and continue()", async () => {
    const d = await open();
    const tx = d.transaction(["rows", "other"], "readwrite");
    for (const [id, n] of [
      ["x", 3],
      ["y", 1],
      ["z", 2],
    ] as const)
      await tx.objectStore("rows").put({ id, n });
    const seen: string[] = [];
    let cur = await tx.objectStore("rows").index("byN").openCursor(null, "prev");
    while (cur) {
      seen.push(cur.value.id);
      cur = await cur.continue();
    }
    expect(seen).toEqual(["x", "z", "y"]);
    for (let c = await tx.objectStore("rows").openCursor(); c; c = await c.continue()) {
      if (c.value.id === "y") await c.delete();
    }
    await tx.done;
    expect(await d.getAllKeys("rows")).toEqual(["x", "z"]);
  });

  it("gives a single-store transaction its store, and done resolves once committed", async () => {
    const d = await open();
    const tx = d.transaction("rows", "readwrite");
    await tx.store.put({ id: "q", n: 9 });
    await tx.done;
    expect(await d.get("rows", "q")).toEqual({ id: "q", n: 9 });
  });

  it("rejects done when the transaction aborts, and nothing is written", async () => {
    const d = await open();
    const tx = d.transaction("rows", "readwrite");
    await tx.store.put({ id: "gone", n: 1 });
    tx.abort();
    await expect(tx.done).rejects.toThrow();
    expect(await d.get("rows", "gone")).toBeUndefined();
  });

  it("rejects a failed request with its error, and the transaction aborts", async () => {
    const d = await open();
    await d.put("rows", { id: "k", n: 1 });
    const tx = d.transaction("rows", "readwrite");
    const done = tx.done.catch((e: unknown) => e);
    await expect(tx.store.add({ id: "k", n: 2 })).rejects.toMatchObject({ name: "ConstraintError" });
    expect(await done).toBeInstanceOf(Error);
    expect(await d.get("rows", "k")).toEqual({ id: "k", n: 1 });
  });
});
