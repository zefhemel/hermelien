// IndexedDB cache: messages per agent, agents, prompts and tasks, the outbox
// and sync metadata.
//
// The cache is what the app paints from on launch, before the network. Every
// key carries the agentId (multi-agent everywhere). Media bytes are never
// stored here (spec: media metadata only).

import { openDB as idbOpen, type DBSchema, type IDBPDatabase, type IDBPTransaction } from "idb";
import type { Agent, Event, Message, Prompt, Snapshot, Task } from "../protocol";
import { timeOf } from "../time";
import { applied, applyAck, applyAgentEvent, failSend, optimisticId, type Applied } from "./apply";

export const DB_NAME = "hermelien";
export const DB_VERSION = 3;

/**
 * A cached message. `ts` is the parsed `createdAt` (ms), used for ordering;
 * `n` is a monotonic write counter that breaks ties between messages with the
 * same `ts` (otherwise IndexedDB would fall back to the primary key, a random
 * UUID for optimistic messages). A message keeps its `n` when it is updated or
 * when the server copy replaces the optimistic one.
 */
export type StoredMessage = Message & { ts: number; n: number };

/** A message waiting to be sent. Its optimistic copy lives in `messages` under id = clientId. */
export interface OutboxItem {
  clientId: string;
  agentId: string;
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
    indexes: { byAgentTime: [string, number, number] };
  };
  agents: { key: string; value: Agent };
  prompts: { key: [string, string]; value: Prompt };
  tasks: { key: [string, string]; value: Task };
  outbox: { key: string; value: OutboxItem };
  meta: { key: string; value: MetaRow };
}

export type DB = IDBPDatabase<HermelienDB>;
type StoreName = "messages" | "agents" | "prompts" | "tasks" | "outbox" | "meta";
type RWTx<S extends StoreName[]> = IDBPTransaction<HermelienDB, S, "readwrite">;

export function openDB(name: string = DB_NAME): Promise<DB> {
  return idbOpen<HermelienDB>(name, DB_VERSION, {
    async upgrade(db, oldVersion, _newVersion, tx) {
      if (oldVersion < 1) {
        db.createObjectStore("messages", { keyPath: ["agentId", "id"] });
        db.createObjectStore("agents", { keyPath: "id" });
        db.createObjectStore("outbox", { keyPath: "clientId" });
        db.createObjectStore("meta", { keyPath: "k" });
      }
      const messages = tx.objectStore("messages");
      if (oldVersion >= 1 && oldVersion < 2) {
        // v1 indexed [agentId, ts]. Number the existing rows in that order so
        // none drop out of the new index (rows without `n` are not indexed).
        const rows = await messages.index("byAgentTime").getAll();
        messages.deleteIndex("byAgentTime");
        let n = 0;
        for (const r of rows) await messages.put({ ...r, n: ++n });
      }
      if (oldVersion < 2) {
        // Ordered by parsed time rather than the RFC 3339 string (Go emits a
        // variable number of fraction digits, which does not sort as text),
        // then by write order.
        messages.createIndex("byAgentTime", ["agentId", "ts", "n"]);
      }
      if (oldVersion < 3) {
        db.createObjectStore("prompts", { keyPath: ["agentId", "id"] });
        db.createObjectStore("tasks", { keyPath: ["agentId", "id"] });
      }
    },
  });
}

let lastN = 0;
/** Strictly increasing, also across reloads (it starts from the clock). */
function nextN(): number {
  lastN = Math.max(Date.now() * 1000, lastN + 1);
  return lastN;
}

function toStored(m: Message, n: number): StoredMessage {
  return { ...m, ts: timeOf(m.createdAt), n };
}

export function fromStored(s: StoredMessage): Message {
  const { ts: _ts, n: _n, ...m } = s;
  return m;
}

function agentRange(agentId: string): IDBKeyRange {
  return IDBKeyRange.bound([agentId, -Infinity, -Infinity], [agentId, Infinity, Infinity]);
}

/** The newest `n` messages of an agent's chat, oldest first. */
export async function loadRecent(db: DB, agentId: string, n = 50): Promise<Message[]> {
  const out: Message[] = [];
  let cur = await db
    .transaction("messages")
    .store.index("byAgentTime")
    .openCursor(agentRange(agentId), "prev");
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

/** An agent's cached prompts (open and closed), oldest first. */
export async function loadPrompts(db: DB, agentId: string): Promise<Prompt[]> {
  const rows = await db.getAll("prompts", idRange(agentId));
  return rows.sort((a, b) => timeOf(a.createdAt) - timeOf(b.createdAt));
}

/** An agent's cached tasks, oldest first. */
export async function loadTasks(db: DB, agentId: string): Promise<Task[]> {
  const rows = await db.getAll("tasks", idRange(agentId));
  return rows.sort((a, b) => timeOf(a.startedAt) - timeOf(b.startedAt));
}

const taskRunning = (t: Task) => t.state === "running" || t.state === "needs_you";

/**
 * Applies journal events and advances the cursor, in one transaction.
 * Returns what the events wrote.
 */
export async function applyEvents(db: DB, events: Event[], cursor: number): Promise<Applied> {
  const tx = db.transaction(["messages", "agents", "prompts", "tasks", "meta"], "readwrite");
  const out = applied(events);
  for (const m of out.messages) await putServerMessage(tx as RWTx<StoreName[]>, m);
  for (const p of out.prompts) await tx.objectStore("prompts").put(p);
  for (const t of out.tasks) await tx.objectStore("tasks").put(t);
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
  const messages = tx.objectStore("messages");
  let cur = await messages.openCursor();
  while (cur) {
    if (!pending.has(cur.value.id)) await cur.delete();
    cur = await cur.continue();
  }
  const agents = tx.objectStore("agents");
  await agents.clear();
  for (const a of s.agents) await agents.put(a);
  for (const m of s.messages) await putServerMessage(tx as RWTx<StoreName[]>, m);
  const prompts = tx.objectStore("prompts");
  for (let pc = await prompts.openCursor(); pc; pc = await pc.continue()) {
    if (pc.value.state === "open") await pc.delete();
  }
  for (const p of s.prompts) await prompts.put(p);
  const tasks = tx.objectStore("tasks");
  for (let tc = await tasks.openCursor(); tc; tc = await tc.continue()) {
    if (taskRunning(tc.value)) await tc.delete();
  }
  for (const t of s.tasks) await tasks.put(t);
  await tx.objectStore("meta").put({ k: "cursor", v: s.cursor });
  await tx.done;
}

/**
 * Removes each agent's oldest messages beyond the newest `perAgent`. Messages
 * waiting in the outbox are never removed. Closed prompts and ended tasks
 * older than an agent's oldest remaining message go too (their place in the
 * chat is gone). Returns the number of messages removed.
 */
export async function purge(db: DB, perAgent = 2000): Promise<number> {
  const tx = db.transaction(["messages", "outbox", "prompts", "tasks"], "readwrite");
  const pending = new Set(await tx.objectStore("outbox").getAllKeys());
  const store = tx.objectStore("messages");
  const agentIds = new Set((await store.getAllKeys()).map((k) => k[0]));
  const index = store.index("byAgentTime");
  let removed = 0;
  for (const agentId of agentIds) {
    if ((await index.count(agentRange(agentId))) <= perAgent) continue;
    let seen = 0;
    let cur = await index.openCursor(agentRange(agentId), "prev");
    while (cur) {
      if (seen < perAgent) seen++;
      else if (!(cur.value.clientId && pending.has(cur.value.clientId))) {
        await cur.delete();
        removed++;
      }
      cur = await cur.continue();
    }
    const oldest = (await index.openCursor(agentRange(agentId)))?.value.ts ?? 0;
    const prompts = tx.objectStore("prompts");
    for (let pc = await prompts.openCursor(idRange(agentId)); pc; pc = await pc.continue()) {
      if (pc.value.state !== "open" && timeOf(pc.value.createdAt) < oldest) await pc.delete();
    }
    const tasks = tx.objectStore("tasks");
    for (let tc = await tasks.openCursor(idRange(agentId)); tc; tc = await tc.continue()) {
      if (!taskRunning(tc.value) && timeOf(tc.value.startedAt) < oldest) await tc.delete();
    }
  }
  await tx.done;
  return removed;
}

/** Runs `purge` in idle time, at least `delayMs` after boot (never during launch). */
export function schedulePurge(db: DB, delayMs = 10_000): () => void {
  let idle: number | undefined;
  const timer = setTimeout(() => {
    const run = () => void purge(db).catch(() => {});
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
  /** The composer draft per agent (main.tsx). */
  [draft: `draft:${string}`]: string;
  /** Measured row heights per agent (chat/heightCache.ts). */
  [heights: `heights:${string}`]: Record<string, number>;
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
