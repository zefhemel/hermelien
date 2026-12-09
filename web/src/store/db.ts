// IndexedDB cache: messages per chat, agents, prompts and tasks, the outbox
// and sync metadata.
//
// The cache is what the app paints from on launch, before the network. Every
// key carries the agentId (multi-agent everywhere), and messages, prompts and
// tasks carry their chat key (`chat`), which is what they are loaded by.
// Media bytes are never stored here (spec: media metadata only).

import type { DBSchema, IDBPDatabase, IDBPObjectStore, IDBPTransaction } from "idb";
import { isLiveTask, keyOf } from "../model";
import type { Agent, Event, Message, Prompt, Snapshot, Task } from "../protocol";
import { timeOf } from "../time";
import { applied, applyAck, applyAgentEvent, failSend, optimisticId, type Applied } from "./apply";
import { openDB as idbOpen } from "./idb";

export const DB_NAME = "hermelien";
export const DB_VERSION = 4;

/** A cached row of a chat: `chat` is its chat key (model.ts keyOf). */
type InChat<T> = T & { chat: string };

/**
 * A cached message. `ts` is the parsed `createdAt` (ms), used for ordering;
 * `n` is a monotonic write counter that breaks ties between messages with the
 * same `ts` (otherwise IndexedDB would fall back to the primary key, a random
 * UUID for optimistic messages). A message keeps its `n` when it is updated or
 * when the server copy replaces the optimistic one.
 */
export type StoredMessage = InChat<Message> & { ts: number; n: number };

/** A message waiting to be sent. Its optimistic copy lives in `messages` under id = clientId. */
export interface OutboxItem {
  clientId: string;
  agentId: string;
  /** The chat's session; none for the Bot Chat (no index uses it: no version bump). */
  sessionId?: string;
  text: string;
  createdAt: string;
  /** Monotonic queue order. */
  n: number;
}

export interface MetaRow {
  k: string;
  v: unknown;
}

interface HermelienDB extends DBSchema {
  messages: {
    key: [string, string];
    value: StoredMessage;
    indexes: { byChatTime: [string, number, number] };
  };
  agents: { key: string; value: Agent };
  prompts: { key: [string, string]; value: InChat<Prompt>; indexes: { byChat: string } };
  tasks: { key: [string, string]; value: InChat<Task>; indexes: { byChat: string } };
  outbox: { key: string; value: OutboxItem };
  meta: { key: string; value: MetaRow };
}

export type DB = IDBPDatabase<HermelienDB>;
type StoreName = "messages" | "agents" | "prompts" | "tasks" | "outbox" | "meta";
type RWTx<S extends StoreName[]> = IDBPTransaction<HermelienDB, S, "readwrite">;

/** Set when an upgrade throws (openCache), so openDB tells it from other failed opens. */
let upgradeFailed = false;

/**
 * Opens the cache. One whose upgrade fails is dropped and opened empty: the
 * cursor starts at 0, so the server resyncs it with a snapshot. Any other
 * failure (no IndexedDB; a newer version, from another tab or before a
 * rollback) rejects and leaves the data alone: the app runs without a cache.
 */
export async function openDB(name: string = DB_NAME): Promise<DB> {
  upgradeFailed = false;
  let db: DB;
  try {
    db = await openCache(name);
  } catch (err) {
    if (!upgradeFailed) throw err;
    await deleteDB(name);
    db = await openCache(name);
  }
  // A newer build (another tab) or a delete wants the database: close, so
  // that open isn't blocked (idb.ts), and run on without a cache.
  db.addEventListener("versionchange", () => {
    db.close();
    cache = null;
  });
  return (cache = db);
}

/**
 * The cache opened last (main.tsx's at boot), shared with the lazy chunks so
 * they open no connection of their own; null without one, or once deleted.
 */
export let cache: DB | null = null;

/** Deletes the cache (a failed upgrade, or logout). Never rejects. */
export function deleteDB(name: string = DB_NAME): Promise<void> {
  cache = null;
  return new Promise<void>((resolve) => {
    try {
      const req = indexedDB.deleteDatabase(name);
      req.onsuccess = req.onerror = req.onblocked = () => resolve();
    } catch {
      resolve();
    }
  });
}

const openCache = (name: string) =>
  idbOpen<HermelienDB>(name, DB_VERSION, {
    async upgrade(db, oldVersion, _newVersion, tx) {
      try {
        await upgrade(db, oldVersion, tx);
      } catch {
        // Rejects the open (openDB then drops the cache), whose error is the one handled.
        upgradeFailed = true;
        tx.done.catch(() => {});
        tx.abort();
      }
    },
  });

type UpgradeTx = IDBPTransaction<HermelienDB, StoreName[], "versionchange">;

async function upgrade(db: DB, oldVersion: number, tx: UpgradeTx): Promise<void> {
  if (oldVersion < 1) {
    db.createObjectStore("messages", { keyPath: ["agentId", "id"] });
    db.createObjectStore("agents", { keyPath: "id" });
    db.createObjectStore("outbox", { keyPath: "clientId" });
    db.createObjectStore("meta", { keyPath: "k" });
  }
  const messages = tx.objectStore("messages");
  // The index of earlier versions, which the schema no longer names.
  const legacy = messages as unknown as IDBPObjectStore<unknown, ["messages"], "messages", "versionchange">;
  if (oldVersion >= 1 && oldVersion < 2) {
    // v1 indexed [agentId, ts]. Number the existing rows in that order so
    // none drop out of the new index (rows without `n` are not indexed).
    const rows: StoredMessage[] = await legacy.index("byAgentTime").getAll();
    legacy.deleteIndex("byAgentTime");
    let n = 0;
    for (const r of rows) await messages.put({ ...r, n: ++n });
  }
  if (oldVersion < 3) {
    db.createObjectStore("prompts", { keyPath: ["agentId", "id"] });
    db.createObjectStore("tasks", { keyPath: ["agentId", "id"] });
  }
  if (oldVersion < 4) {
    // v2 and v3 indexed [agentId, ts, n]. Every row so far is its agent's
    // Bot Chat's (no sessionId), so its chat key is the agent id.
    if (oldVersion > 1) legacy.deleteIndex("byAgentTime");
    for (const name of ["messages", "prompts", "tasks"]) {
      // Typed as messages: each row only gains its chat key.
      const store = tx.objectStore(name as "messages");
      for (const r of await store.getAll()) await store.put(withChat(r));
    }
    // Ordered by parsed time rather than the RFC 3339 string (Go emits a
    // variable number of fraction digits, which does not sort as text),
    // then by write order.
    messages.createIndex("byChatTime", ["chat", "ts", "n"]);
    tx.objectStore("prompts").createIndex("byChat", "chat");
    tx.objectStore("tasks").createIndex("byChat", "chat");
  }
}

let lastN = 0;
/** Strictly increasing, also across reloads (it starts from the clock). */
function nextN(): number {
  lastN = Math.max(Date.now() * 1000, lastN + 1);
  return lastN;
}

const withChat = <T extends { agentId: string; sessionId?: string }>(x: T): InChat<T> => ({ ...x, chat: keyOf(x) });

/** A cached row without its storage-only chat key. */
function bare<T>({ chat: _, ...x }: InChat<T>): T {
  return x as T;
}

function toStored(m: Message, n: number): StoredMessage {
  return { ...withChat(m), ts: timeOf(m.createdAt), n };
}

export function fromStored(s: StoredMessage): Message {
  const { ts: _ts, n: _n, ...m } = s;
  return bare(m);
}

export function chatRange(chat: string): IDBKeyRange {
  return IDBKeyRange.bound([chat, -Infinity, -Infinity], [chat, Infinity, Infinity]);
}

/** The newest `n` messages of a chat (by chat key), oldest first. */
export async function loadRecent(db: DB, chat: string, n = 50): Promise<Message[]> {
  const out: Message[] = [];
  let cur = await db
    .transaction("messages")
    .store.index("byChatTime")
    .openCursor(chatRange(chat), "prev");
  while (cur && out.length < n) {
    out.push(fromStored(cur.value));
    cur = await cur.continue();
  }
  return out.reverse();
}

/**
 * Writes a server message. An optimistic copy stored under its clientId is
 * dropped once the server's version (with a different id) arrives.
 */
async function putServerMessage(tx: RWTx<StoreName[]>, m: Message): Promise<void> {
  const store = tx.objectStore("messages");
  let n = (await store.get([m.agentId, m.id]))?.n;
  const localId = optimisticId(m);
  if (localId) {
    const key: [string, string] = [m.agentId, localId];
    const local = await store.get(key);
    if (local) {
      n ??= local.n;
      await store.delete(key);
    }
  }
  await store.put(toStored(m, n ?? nextN()));
}

function idRange(agentId: string): IDBKeyRange {
  // [agentId] sorts before every [agentId, id], and an array after any string.
  return IDBKeyRange.bound([agentId], [agentId, []]);
}

/** A chat's cached prompts (open and closed), oldest first. */
export async function loadPrompts(db: DB, chat: string): Promise<Prompt[]> {
  const rows = await db.transaction("prompts").store.index("byChat").getAll(chat);
  return rows.map(bare<Prompt>).sort((a, b) => timeOf(a.createdAt) - timeOf(b.createdAt));
}

/** A chat's cached tasks, oldest first. */
export async function loadTasks(db: DB, chat: string): Promise<Task[]> {
  const rows = await db.transaction("tasks").store.index("byChat").getAll(chat);
  return rows.map(bare<Task>).sort((a, b) => timeOf(a.startedAt) - timeOf(b.startedAt));
}

/**
 * Applies journal events and advances the cursor, in one transaction.
 * Returns what the events wrote.
 */
export async function applyEvents(db: DB, events: Event[], cursor: number): Promise<Applied> {
  const tx = db.transaction(["messages", "agents", "prompts", "tasks", "meta"], "readwrite");
  const out = applied(events);
  for (const m of out.messages) await putServerMessage(tx as RWTx<StoreName[]>, m);
  for (const p of out.prompts) await tx.objectStore("prompts").put(withChat(p));
  for (const t of out.tasks) await tx.objectStore("tasks").put(withChat(t));
  // Agents from the raw events: a status change merges into the stored row.
  const agents = tx.objectStore("agents");
  for (const e of events) {
    if (e.type !== "agent.upserted" && e.type !== "agent.status") continue;
    const a = applyAgentEvent(await agents.get(e.agentId), e);
    if (a) await agents.put(a);
  }
  await tx.objectStore("meta").put({ k: "cursor", v: cursor });
  await tx.done;
  return out;
}

/**
 * Replaces the cache with a snapshot (the cursor was older than the server's
 * compacted journal). Optimistic messages still in the outbox are kept. The
 * snapshot lists only open prompts and running or recent tasks, so cached
 * prompts and tasks that are still open or running are replaced by it, and
 * finished ones (which can't change any more) are kept.
 */
export async function applySnapshot(db: DB, s: Snapshot): Promise<void> {
  const tx = db.transaction(["messages", "agents", "prompts", "tasks", "outbox", "meta"], "readwrite");
  const pending = new Set(await tx.objectStore("outbox").getAllKeys());
  // Deletes the rows of a store that match.
  const drop = async <T>(name: "messages" | "prompts" | "tasks", match: (row: T) => boolean) => {
    for (let c = await tx.objectStore(name).openCursor(); c; c = await c.continue()) {
      if (match(c.value as T)) await c.delete();
    }
  };
  await drop<StoredMessage>("messages", (m) => !pending.has(m.id));
  const agents = tx.objectStore("agents");
  await agents.clear();
  for (const a of s.agents) await agents.put(a);
  for (const m of s.messages) await putServerMessage(tx as RWTx<StoreName[]>, m);
  await drop<Prompt>("prompts", (p) => p.state === "open");
  for (const p of s.prompts) await tx.objectStore("prompts").put(withChat(p));
  await drop("tasks", isLiveTask);
  for (const t of s.tasks) await tx.objectStore("tasks").put(withChat(t));
  await tx.objectStore("meta").put({ k: "cursor", v: s.cursor });
  await tx.done;
}

/**
 * Runs `purge` (store/purge.ts, its own chunk) in idle time, at least
 * `delayMs` after boot (never during launch). A chunk that fails to load
 * skips this purge; the next launch tries again.
 */
export function schedulePurge(db: DB, delayMs = 10_000): () => void {
  let idle: number | undefined;
  const timer = setTimeout(() => {
    const run = () => void import("./purge").then((m) => m.purge(db)).catch(() => {});
    if (typeof requestIdleCallback === "function") idle = requestIdleCallback(run, { timeout: 30_000 });
    else run();
  }, delayMs);
  return () => {
    clearTimeout(timer);
    if (idle !== undefined && typeof cancelIdleCallback === "function") cancelIdleCallback(idle);
  };
}

/** Asks the browser to keep this origin's storage (spec: after install). */
export async function requestPersist(): Promise<boolean> {
  const storage = typeof navigator !== "undefined" ? navigator.storage : undefined;
  if (!storage?.persist) return false;
  try {
    if (await storage.persisted?.()) return true;
    return await storage.persist();
  } catch {
    return false;
  }
}

// ---- Outbox ----------------------------------------------------------------

/** Queues an optimistic message: the outbox row plus its cached copy, atomically. */
export async function putOutbox(db: DB, m: Message): Promise<void> {
  if (!m.clientId) throw new Error("outbox message needs a clientId");
  const tx = db.transaction(["outbox", "messages"], "readwrite");
  const n = nextN();
  await tx.objectStore("outbox").put({
    clientId: m.clientId,
    agentId: m.agentId,
    sessionId: m.sessionId,
    text: m.text,
    createdAt: m.createdAt,
    n,
  });
  await tx.objectStore("messages").put(toStored(m, n));
  await tx.done;
}

/** Outbox rows in the order they were queued. */
export async function getOutbox(db: DB): Promise<OutboxItem[]> {
  const rows = await db.getAll("outbox");
  return rows.sort((a, b) => a.n - b.n);
}

/** The optimistic copy of an outbox row, for when the cached one is gone. */
const queuedCopy = (o: OutboxItem): Message => ({
  id: o.clientId,
  agentId: o.agentId,
  sessionId: o.sessionId,
  clientId: o.clientId,
  role: "user",
  text: o.text,
  state: "sending",
  createdAt: o.createdAt,
});

/**
 * Handles an `ack`: drops the outbox row and moves the optimistic copy to the
 * server's id. Returns the acked message as written (it carries the clientId
 * whose copy it replaces), or null for a duplicate/unknown ack.
 */
export async function ackOutbox(db: DB, clientId: string, messageId: string): Promise<Message | null> {
  const tx = db.transaction(["outbox", "messages"], "readwrite");
  const outbox = tx.objectStore("outbox");
  const item = await outbox.get(clientId);
  if (!item) {
    await tx.done;
    return null;
  }
  await outbox.delete(clientId);
  const messages = tx.objectStore("messages");
  const localKey: [string, string] = [item.agentId, clientId];
  const local = await messages.get(localKey);
  const server = await messages.get([item.agentId, messageId]);
  // A retried message is stored under its server id while it is resent.
  const base = server ? fromStored(server) : local ? fromStored(local) : queuedCopy(item);
  const result = applyAck({ ...base, clientId }, messageId);
  await messages.put(toStored(result, server?.n ?? local?.n ?? item.n));
  if (local && messageId !== clientId) await messages.delete(localKey);
  await tx.done;
  return result;
}

/**
 * The server refused a queued send (e.g. too long): drops the outbox row so it
 * is not resent on every reconnect, and marks the cached copy failed. Returns
 * the failed message, or null if it was not in the outbox.
 */
export async function failOutbox(db: DB, clientId: string): Promise<Message | null> {
  const tx = db.transaction(["outbox", "messages"], "readwrite");
  const item = await tx.objectStore("outbox").get(clientId);
  if (!item) {
    await tx.done;
    return null;
  }
  await tx.objectStore("outbox").delete(clientId);
  const messages = tx.objectStore("messages");
  let local = await messages.get([item.agentId, clientId]);
  // A retried message is stored under its server id while it is resent.
  for (let c = local ? null : await messages.openCursor(idRange(item.agentId)); c && !local; c = await c.continue()) {
    if (c.value.clientId === clientId) local = c.value;
  }
  const failed = failSend(local ? fromStored(local) : queuedCopy(item));
  await messages.put(toStored(failed, local?.n ?? item.n));
  await tx.done;
  return failed;
}

// ---- Meta ------------------------------------------------------------------

/** What each meta row holds, by key. */
export interface Meta {
  /** The sync cursor (seq of the last applied event). */
  cursor: number;
  /** The agent shown last. */
  lastAgent: string;
  /** When this device last viewed each chat, by chat key, for the unread dot (src/chats/viewed.ts). */
  viewed: Viewed;
  /** The composer draft per agent (main.tsx). */
  [draft: `draft:${string}`]: string;
  /** Measured row heights per agent (chat/heightCache.ts). */
  [heights: `heights:${string}`]: Record<string, number>;
}

/** Last-viewed times (ms) per chat key; chats never viewed count from `since`. */
export interface Viewed {
  since: number;
  at: Record<string, number>;
}

export type MetaKey = keyof Meta;

export async function getMeta<K extends MetaKey>(db: DB, k: K): Promise<Meta[K] | undefined> {
  return (await db.get("meta", k))?.v as Meta[K] | undefined;
}

export async function setMeta<K extends MetaKey>(db: DB, k: K, v: Meta[K]): Promise<void> {
  await db.put("meta", { k, v });
}

export async function getCursor(db: DB): Promise<number> {
  return (await getMeta(db, "cursor")) ?? 0;
}

export async function getAgents(db: DB): Promise<Agent[]> {
  return db.getAll("agents");
}
