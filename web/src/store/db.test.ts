import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { openDB as idbOpen } from "idb";
import type { Event, Message, Prompt, Task, WireMessage } from "../protocol";
import {
  ackOutbox,
  applyEvents,
  applySnapshot,
  cache,
  failOutbox,
  getCursor,
  getMeta,
  getOutbox,
  loadPrompts,
  loadRecent,
  loadTasks,
  openDB,
  putOutbox,
  setMeta,
  type DB,
} from "./db";
import { purge } from "./purge";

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

function msg(agentId: string, i: number, extra: Partial<WireMessage> = {}): WireMessage {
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

/** An optimistic message not yet acked. */
const sending = (m: WireMessage): Message => ({ ...m, state: "sending" });

function upserted(m: WireMessage, seq: number): Event {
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

  it("keeps write order for messages with the same timestamp", async () => {
    // Optimistic ids are random UUIDs; with equal timestamps the primary key
    // must not decide the order.
    const at = "2026-12-01T00:00:05.123Z";
    const z = sending(msg("default", 1, { id: "z", clientId: "z", text: "first", createdAt: at }));
    const a = sending(msg("default", 2, { id: "a", clientId: "a", text: "second", createdAt: at }));
    await putOutbox(db, z);
    await putOutbox(db, a);
    expect((await loadRecent(db, "default")).map((m) => m.id)).toEqual(["z", "a"]);

    // Server messages too: arrival order, not id order.
    const y = msg("default", 3, { id: "y", createdAt: "2026-12-01T00:00:09Z" });
    const b = msg("default", 4, { id: "b", createdAt: "2026-12-01T00:00:09Z" });
    await applyEvents(db, [upserted(y, 1), upserted(b, 2)], 2);
    // Re-upserting an existing message keeps its place.
    await applyEvents(db, [upserted({ ...y, text: "edited" }, 3)], 3);
    // The server copy of "z" replaces the optimistic one in place.
    await applyEvents(db, [upserted({ ...z, id: "s-z", state: "complete" }, 4)], 4);
    expect((await loadRecent(db, "default")).map((m) => m.id)).toEqual(["s-z", "a", "y", "b"]);
  });

  it("migrates a version 1 cache without losing messages", async () => {
    const name = `${dbName}-v1`;
    const v1 = await idbOpen(name, 1, {
      upgrade(d) {
        const m = d.createObjectStore("messages", { keyPath: ["agentId", "id"] });
        m.createIndex("byAgentTime", ["agentId", "ts"]);
        d.createObjectStore("agents", { keyPath: "id" });
        d.createObjectStore("outbox", { keyPath: "clientId" });
        d.createObjectStore("meta", { keyPath: "k" });
      },
    });
    for (const i of [2, 1, 3]) {
      const m = msg("default", i);
      await v1.put("messages", { ...m, ts: Date.parse(m.createdAt) });
    }
    v1.close();

    const db2 = await openDB(name);
    try {
      expect((await loadRecent(db2, "default")).map((m) => m.id)).toEqual(["m1", "m2", "m3"]);
      expect(await loadRecent(db2, "default")).toEqual([msg("default", 1), msg("default", 2), msg("default", 3)]);
      expect(await loadPrompts(db2, "default")).toEqual([]);
      expect(await loadTasks(db2, "default")).toEqual([]);
    } finally {
      db2.close();
      indexedDB.deleteDatabase(name);
    }
  });

  /** A version 3 cache, as the previous release left it. */
  async function v3Cache(name: string, opts: { brokenIndex?: boolean } = {}) {
    const v3 = await idbOpen(name, 3, {
      upgrade(d) {
        const m = d.createObjectStore("messages", { keyPath: ["agentId", "id"] });
        if (!opts.brokenIndex) m.createIndex("byAgentTime", ["agentId", "ts", "n"]);
        d.createObjectStore("agents", { keyPath: "id" });
        d.createObjectStore("outbox", { keyPath: "clientId" });
        d.createObjectStore("meta", { keyPath: "k" });
        d.createObjectStore("prompts", { keyPath: ["agentId", "id"] });
        d.createObjectStore("tasks", { keyPath: ["agentId", "id"] });
      },
    });
    for (const [i, m] of [msg("default", 2), msg("default", 1), msg("other", 3)].entries()) {
      await v3.put("messages", { ...m, ts: Date.parse(m.createdAt), n: i + 1 });
    }
    await v3.put("prompts", { id: "p1", agentId: "default", kind: "approval", state: "open", createdAt: new Date(T0).toISOString(), messageId: "", title: "", detail: "", cautious: false, answer: "" });
    await v3.put("tasks", { id: "t1", agentId: "default", kind: "process", state: "running", title: "", summary: "", startedAt: new Date(T0).toISOString(), canSteer: false, canStop: false, messageId: "" });
    await v3.put("meta", { k: "cursor", v: 42 });
    await v3.put("outbox", { clientId: "c1", agentId: "default", text: "unsent", createdAt: new Date(T0).toISOString(), n: 1 });
    v3.close();
  }

  it("upgrades a version 3 cache: every row is the Bot Chat's", async () => {
    const name = `${dbName}-v3`;
    await v3Cache(name);
    const db2 = await openDB(name);
    try {
      expect(db2.version).toBe(4);
      expect([...db2.transaction("messages").store.indexNames]).toEqual(["byChatTime"]);
      expect((await db2.getAll("messages")).map((r) => [r.id, r.chat])).toEqual([
        ["m1", "default"],
        ["m2", "default"],
        ["m3", "other"],
      ]);
      expect((await db2.getAll("prompts")).map((r) => r.chat)).toEqual(["default"]);
      expect((await db2.getAll("tasks")).map((r) => r.chat)).toEqual(["default"]);
      expect(await loadRecent(db2, "default")).toEqual([msg("default", 1), msg("default", 2)]);
      expect((await loadPrompts(db2, "default")).map((p) => p.id)).toEqual(["p1"]);
      expect((await loadTasks(db2, "default")).map((t) => t.id)).toEqual(["t1"]);
      expect(await loadPrompts(db2, "default")).not.toHaveProperty("0.chat");
      expect(await getCursor(db2)).toBe(42);
    } finally {
      db2.close();
      indexedDB.deleteDatabase(name);
    }
  });

  it("drops a cache whose upgrade fails, and starts empty (resynced from a snapshot)", async () => {
    const name = `${dbName}-broken`;
    await v3Cache(name, { brokenIndex: true });
    const db2 = await openDB(name);
    try {
      expect(db2.version).toBe(4);
      expect(await getCursor(db2)).toBe(0);
      expect(await db2.getAll("messages")).toEqual([]);
      // The unsent message goes with the dropped cache.
      expect(await getOutbox(db2)).toEqual([]);
      await applyEvents(db2, [upserted(msg("default", 1), 1)], 1);
      expect(await loadRecent(db2, "default")).toEqual([msg("default", 1)]);
    } finally {
      db2.close();
      indexedDB.deleteDatabase(name);
    }
  });

  it("leaves a newer cache alone (another tab, or a rollback): the open fails and the app runs without it", async () => {
    const name = `${dbName}-v5`;
    const v5 = await idbOpen(name, 5, {
      upgrade(d) {
        d.createObjectStore("meta", { keyPath: "k" });
        d.createObjectStore("outbox", { keyPath: "clientId" });
      },
    });
    await v5.put("meta", { k: "draft:default", v: "half a thought" });
    await v5.put("outbox", { clientId: "c1", agentId: "default", text: "unsent", createdAt: new Date(T0).toISOString(), n: 1 });
    v5.close();
    try {
      await expect(openDB(name)).rejects.toThrow();
      const again = await idbOpen(name, 5);
      expect(await again.get("meta", "draft:default")).toEqual({ k: "draft:default", v: "half a thought" });
      expect(await again.getAll("outbox")).toHaveLength(1);
      again.close();
    } finally {
      indexedDB.deleteDatabase(name);
    }
  });

  it("doesn't wait on a tab of an older build holding the cache open: the open fails and the app runs without it", async () => {
    const name = `${dbName}-held`;
    await v3Cache(name);
    // An older build never closes on versionchange.
    const old = await idbOpen(name, 3);
    try {
      await expect(openDB(name)).rejects.toBeTruthy();
      expect(cache).toBe(db);
      // Once the old tab goes, the late open upgrades the cache and closes:
      // it blocks no one, and is not the shared cache.
      old.close();
      let blocked = false;
      const later = await idbOpen(name, 5, { blocked: () => (blocked = true) });
      expect(blocked).toBe(false);
      expect([...later.objectStoreNames]).toContain("prompts");
      expect(cache).toBe(db);
      later.close();
    } finally {
      old.close();
      indexedDB.deleteDatabase(name);
    }
  });

  it("closes its connection when a newer build opens the cache, so that open isn't blocked", async () => {
    const name = `${dbName}-newer`;
    const mine = await openDB(name);
    expect(cache).toBe(mine);
    let blocked = false;
    const newer = await idbOpen(name, 5, { blocked: () => (blocked = true) });
    try {
      expect(blocked).toBe(false);
      expect(cache).toBeNull();
    } finally {
      newer.close();
      indexedDB.deleteDatabase(name);
    }
  });

  it("loads each chat's own messages, prompts and tasks", async () => {
    const inS2 = { sessionId: "s2" };
    const p = (id: string, extra: Partial<Prompt> = {}): Event => ({
      seq: 0,
      agentId: "default",
      type: "prompt.upserted",
      data: { id, agentId: "default", kind: "approval", state: "open", createdAt: new Date(T0).toISOString(), messageId: "", title: "", detail: "", cautious: false, answer: "", ...extra },
    });
    const t = (id: string, extra: Partial<Task> = {}): Event => ({
      seq: 0,
      agentId: "default",
      type: "task.upserted",
      data: { id, agentId: "default", kind: "process", state: "running", title: "", summary: "", startedAt: new Date(T0).toISOString(), canSteer: false, canStop: false, messageId: "", ...extra },
    });
    await applyEvents(
      db,
      [
        upserted(msg("default", 1), 1),
        upserted(msg("default", 2, inS2), 2),
        upserted(msg("default", 3), 3),
        p("p:home"),
        p("p:s2", inS2),
        t("t:home"),
        t("t:s2", inS2),
      ],
      3,
    );
    expect((await loadRecent(db, "default")).map((m) => m.id)).toEqual(["m1", "m3"]);
    expect(await loadRecent(db, "default/s2")).toEqual([msg("default", 2, inS2)]);
    expect((await loadPrompts(db, "default/s2")).map((x) => x.id)).toEqual(["p:s2"]);
    expect((await loadPrompts(db, "default")).map((x) => x.id)).toEqual(["p:home"]);
    expect((await loadTasks(db, "default/s2")).map((x) => x.id)).toEqual(["t:s2"]);
    expect((await loadTasks(db, "default")).map((x) => x.id)).toEqual(["t:home"]);
  });

  for (const [what, settle] of [
    ["acked", (c: string) => ackOutbox(db, c, "m9")],
    ["failed", (c: string) => failOutbox(db, c)],
  ] as const) {
    it(`a message of another chat ${what} with its cached copy gone stays in that chat`, async () => {
      await putOutbox(db, sending({ ...msg("default", 9, { sessionId: "s2" }), id: "c9", clientId: "c9" }));
      const tx = db.transaction("messages", "readwrite");
      await tx.objectStore("messages").clear();
      await tx.done;
      expect((await settle("c9"))?.sessionId).toBe("s2");
      expect((await loadRecent(db, "default/s2")).map((m) => m.text)).toEqual(["message 9"]);
      expect(await loadRecent(db, "default")).toEqual([]);
    });
  }

  it("purge keeps per agent the Bot Chat and the 5 latest other chats, each trimmed", async () => {
    // The Bot Chat is older than every other chat, and still kept whole.
    const events: Event[] = Array.from({ length: 6 }, (_, i) => upserted(msg("default", i), 0));
    // Six other chats of 5 messages each; s1 is the least recent.
    for (let c = 1; c <= 6; c++) {
      for (let i = 0; i < 5; i++) events.push(upserted(msg("default", c * 100 + i, { sessionId: `s${c}` }), 0));
    }
    // Another agent's chat is ranked among its own.
    events.push(upserted(msg("b", 1, { sessionId: "x" }), 0));
    const closed = (id: string, sessionId: string): Event => ({
      seq: 0,
      agentId: "default",
      type: "prompt.upserted",
      data: { id, agentId: "default", sessionId, kind: "approval", state: "answered", createdAt: new Date(T0).toISOString(), messageId: "", title: "", detail: "", cautious: false, answer: "" },
    });
    events.push(closed("p:s1", "s1"), { ...closed("p:s1-open", "s1"), data: { ...closed("p:s1-open", "s1").data, state: "open" } } as Event);
    await applyEvents(db, events, 1);

    expect(await purge(db, 2000, 3)).toBe(5 + 5 * 2);
    expect(await loadRecent(db, "default")).toHaveLength(6);
    expect(await loadRecent(db, "default/s1")).toEqual([]);
    for (let c = 2; c <= 6; c++) {
      expect((await loadRecent(db, `default/s${c}`)).map((m) => m.id)).toEqual([`m${c * 100 + 2}`, `m${c * 100 + 3}`, `m${c * 100 + 4}`]);
    }
    expect(await loadRecent(db, "b/x")).toHaveLength(1);
    expect((await loadPrompts(db, "default/s1")).map((x) => x.id)).toEqual(["p:s1-open"]);
    expect(await purge(db, 2000, 3)).toBe(0);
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
    const pending = sending(msg("default", 999, { id: "c1", clientId: "c1" }));
    await putOutbox(db, pending);

    const fresh = [msg("default", 1000), msg("default", 1001)];
    await applySnapshot(db, {
      cursor: 5000,
      agents: [{ id: "default", name: "Hermes", title: "", avatar: "", status: "", unread: 0 }],
      messages: fresh,
      prompts: [],
      tasks: [],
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
    await putOutbox(db, sending(msg("default", -5, { id: "c-old", clientId: "c-old" })));
    // A small agent is untouched.
    await applyEvents(db, [upserted(msg("small", 1), total + 1)], total + 1);
    // Cards from before the oldest kept message go, unless still open or running.
    const at = (sec: number) => new Date(T0 + sec * 1000).toISOString();
    const p = (id: string, state: Prompt["state"], sec: number): Event => ({
      seq: 0,
      agentId: "default",
      type: "prompt.upserted",
      data: { id, agentId: "default", kind: "approval", state, createdAt: at(sec), messageId: "", title: "", detail: "", cautious: false, answer: "" },
    });
    const t = (id: string, state: Task["state"], sec: number): Event => ({
      seq: 0,
      agentId: "default",
      type: "task.upserted",
      data: { id, agentId: "default", kind: "process", state, title: "", summary: "", startedAt: at(sec), canSteer: false, canStop: false, messageId: "" },
    });
    await applyEvents(
      db,
      [p("p:old", "answered", -10), p("p:open", "open", -10), p("p:new", "answered", 50), t("t:old", "done", -10), t("t:run", "running", -10)],
      total + 2,
    );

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
    expect((await loadPrompts(db, "default")).map((x) => x.id)).toEqual(["p:open", "p:new"]);
    expect((await loadTasks(db, "default")).map((x) => x.id)).toEqual(["t:run"]);
    expect(await purge(db)).toBe(0);
  }, 30_000); // writes 2100 messages to fake IndexedDB; slow under machine load
});

describe("meta", () => {
  it("keeps each key's own type", async () => {
    await setMeta(db, "lastAgent", "bot");
    await setMeta(db, "draft:bot", "half a thought");
    await setMeta(db, "heights:v2:bot", { m1: 40, __width: 390 });
    const agent: string | undefined = await getMeta(db, "lastAgent");
    const draft: string | undefined = await getMeta(db, "draft:bot");
    const heights: Record<string, number> | undefined = await getMeta(db, "heights:v2:bot");
    expect([agent, draft, heights]).toEqual(["bot", "half a thought", { m1: 40, __width: 390 }]);
    expect(await getMeta(db, "draft:other")).toBeUndefined();
    // @ts-expect-error: a draft is text
    await setMeta(db, "draft:bot", 1);
    // @ts-expect-error: no such key
    await getMeta(db, "nope");
  });
});
