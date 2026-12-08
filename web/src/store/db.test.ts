import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Event, Message } from "../protocol";
import {
  applyEvents,
  applySnapshot,
  getCursor,
  loadRecent,
  openDB,
  purge,
  putOutbox,
  type DB,
} from "./db";

let db: DB;
let dbName = "";
let n = 0;

beforeEach(async () => {
  dbName = `hermelien-test-${++n}`;
  db = await openDB(dbName);
});
afterEach(() => {
  db.close();
  indexedDB.deleteDatabase(dbName);
});

const T0 = Date.parse("2026-12-01T00:00:00Z");

function msg(agentId: string, i: number, extra: Partial<Message> = {}): Message {
  return {
    id: `m${i}`,
    agentId,
    role: i % 2 ? "agent" : "user",
    text: `message ${i}`,
    state: "complete",
    createdAt: new Date(T0 + i * 1000).toISOString(),
    ...extra,
  };
}

function upserted(m: Message, seq: number): Event {
  return { seq, agentId: m.agentId, type: "message.upserted", data: m };
}

describe("db", () => {
  it("applyEvents then loadRecent returns newest 50 ascending", async () => {
    // Insert out of order to prove ordering comes from createdAt, not insertion.
    const msgs = Array.from({ length: 120 }, (_, i) => msg("default", i)).reverse();
    await applyEvents(
      db,
      msgs.map((m, i) => upserted(m, i + 1)),
      120,
    );
    // Another agent's messages never leak in.
    await applyEvents(db, [upserted(msg("other", 500), 121)], 121);

    const recent = await loadRecent(db, "default");
    expect(recent).toHaveLength(50);
    expect(recent.map((m) => m.id)).toEqual(Array.from({ length: 50 }, (_, i) => `m${70 + i}`));
    expect(recent[0]).toEqual(msg("default", 70)); // no storage-only fields leak out
    expect(await getCursor(db)).toBe(121);
  });

  it("orders by time even when timestamps have different fraction widths", async () => {
    const a = msg("default", 1, { id: "a", createdAt: "2026-12-01T00:00:05Z" });
    const b = msg("default", 2, { id: "b", createdAt: "2026-12-01T00:00:05.5Z" });
    await applyEvents(db, [upserted(b, 1), upserted(a, 2)], 2);
    expect((await loadRecent(db, "default")).map((m) => m.id)).toEqual(["a", "b"]);
  });

  it("a later upsert of the same message replaces it", async () => {
    await applyEvents(db, [upserted(msg("default", 1, { state: "streaming", text: "" }), 1)], 1);
    await applyEvents(db, [upserted(msg("default", 1, { text: "pong" }), 2)], 2);
    const recent = await loadRecent(db, "default");
    expect(recent).toHaveLength(1);
    expect(recent[0]).toMatchObject({ id: "m1", state: "complete", text: "pong" });
  });

  it("applies snapshot replacing stale cache", async () => {
    const stale = Array.from({ length: 30 }, (_, i) => msg("default", i));
    await applyEvents(
      db,
      stale.map((m, i) => upserted(m, i + 1)),
      30,
    );
    // An unsent optimistic message survives the snapshot.
    const pending = msg("default", 999, { id: "c1", clientId: "c1", state: "sending" });
    await putOutbox(db, pending);

    const fresh = [msg("default", 1000), msg("default", 1001)];
    await applySnapshot(db, {
      cursor: 5000,
      agents: [{ id: "default", name: "Hermes", title: "", avatar: "", status: "", unread: 0 }],
      messages: fresh,
    });

    const recent = await loadRecent(db, "default");
    expect(recent.map((m) => m.id)).toEqual(["c1", "m1000", "m1001"]);
    expect(await getCursor(db)).toBe(5000);
    expect(await db.get("agents", "default")).toMatchObject({ name: "Hermes" });
  });

  it("purge keeps 2000 newest and outbox messages", async () => {
    const total = 2100;
    const msgs = Array.from({ length: total }, (_, i) => msg("default", i));
    await applyEvents(
      db,
      msgs.map((m, i) => upserted(m, i + 1)),
      total,
    );
    // An old optimistic message still waiting in the outbox.
    await putOutbox(db, msg("default", -5, { id: "c-old", clientId: "c-old", state: "sending" }));
    // A small agent is untouched.
    await applyEvents(db, [upserted(msg("small", 1), total + 1)], total + 1);

    const removed = await purge(db);
    expect(removed).toBe(100);
    const keys = await db.getAllKeys("messages");
    const ids = new Set(keys.filter((k) => k[0] === "default").map((k) => k[1]));
    expect(ids.size).toBe(2001);
    expect(ids.has("c-old")).toBe(true);
    expect(ids.has("m99")).toBe(false);
    expect(ids.has("m100")).toBe(true);
    expect(ids.has(`m${total - 1}`)).toBe(true);
    expect(keys.some((k) => k[0] === "small")).toBe(true);
    expect(await purge(db)).toBe(0);
  });
});
