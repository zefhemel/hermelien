// In-memory chat state as signals. Fine-grained: a streaming delta updates only
// that message's `liveText` signal, and a status change touches only `status`,
// so neither re-renders the list.

import { signal, type Signal } from "@preact/signals";
import type { Agent, Live, Message } from "../protocol";

/** Messages per agent, oldest first. Replaced (never mutated) on every change. */
export const messages: Signal<Map<string, Message[]>> = signal(new Map());

/** Text so far of each streaming message, keyed by message id. */
export const liveText: Map<string, Signal<string>> = new Map();

/** Agent status line ("Thinking…", "Typing…", "") per agent. */
export const status: Signal<Map<string, string>> = signal(new Map());

export const agents: Signal<Map<string, Agent>> = signal(new Map());

/**
 * Agents we're waiting on for a reply, with the time the user sent. Set when
 * this device sends; cleared when the agent's reply starts or after a timeout.
 * Drives the typing indicator before Hermes has said anything.
 */
export const awaitingReply: Signal<Map<string, number>> = signal(new Map());
export const AWAIT_TIMEOUT_MS = 90_000;

/** Ids of messages that should animate in when first shown (sent from here). */
export const freshIds: Set<string> = new Set();

export function markAwaiting(agentId: string, now = Date.now()): void {
  const next = new Map(awaitingReply.value);
  next.set(agentId, now);
  awaitingReply.value = next;
  setTimeout(() => {
    if (awaitingReply.value.get(agentId) === now) clearAwaiting(agentId);
  }, AWAIT_TIMEOUT_MS);
}

export function clearAwaiting(agentId: string): void {
  if (!awaitingReply.value.has(agentId)) return;
  const next = new Map(awaitingReply.value);
  next.delete(agentId);
  awaitingReply.value = next;
}

export type ConnectionState = "connecting" | "online" | "offline";
/** Sync connection state, for the "will send when online" hint. */
export const connection: Signal<ConnectionState> = signal("connecting");

/** Clears all state (tests, or switching to a fresh cache). */
export function resetChat(): void {
  messages.value = new Map();
  liveText.clear();
  freshIds.clear();
  awaitingReply.value = new Map();
  status.value = new Map();
  agents.value = new Map();
  connection.value = "connecting";
}

function timeOf(m: Message): number {
  const t = Date.parse(m.createdAt);
  return Number.isFinite(t) ? t : 0;
}

function setList(agentId: string, list: Message[]): void {
  const next = new Map(messages.value);
  next.set(agentId, list);
  messages.value = next;
}

/** Inserts keeping time order; new messages almost always go at the end. */
function insertSorted(list: Message[], m: Message): void {
  const t = timeOf(m);
  let i = list.length;
  while (i > 0 && timeOf(list[i - 1]) > t) i--;
  list.splice(i, 0, m);
}

/** Replaces an agent's list with messages loaded from the cache. */
export function hydrate(agentId: string, msgs: Message[]): void {
  setList(agentId, [...msgs]);
  for (const m of msgs) syncLive(m);
}

/** Keeps `liveText` in step with a message's journaled state. */
function syncLive(m: Message): void {
  if (m.state === "streaming") {
    const s = liveText.get(m.id);
    if (!s) liveText.set(m.id, signal(m.text));
    else if (m.text.length > s.value.length) s.value = m.text;
  } else {
    liveText.delete(m.id);
  }
}

/**
 * Inserts or replaces a message by id. A server message carrying a clientId
 * replaces the optimistic copy stored under that clientId.
 */
export function upsert(msg: Message): void {
  const list = [...(messages.value.get(msg.agentId) ?? [])];
  let i = list.findIndex((m) => m.id === msg.id);
  if (i < 0 && msg.clientId) {
    i = list.findIndex((m) => m.id === msg.clientId);
  }
  if (i >= 0) {
    list.splice(i, 1);
    // Drop a stale optimistic copy too, if both are present.
    if (msg.clientId && msg.clientId !== msg.id) {
      const j = list.findIndex((m) => m.id === msg.clientId);
      if (j >= 0) list.splice(j, 1);
    }
  }
  insertSorted(list, msg);
  setList(msg.agentId, list);
  syncLive(msg);
  if (msg.role === "agent") clearAwaiting(msg.agentId);
}

/** Removes a message by id (e.g. an optimistic copy superseded by an ack). */
export function remove(agentId: string, id: string): void {
  const list = messages.value.get(agentId);
  if (!list?.some((m) => m.id === id)) return;
  setList(
    agentId,
    list.filter((m) => m.id !== id),
  );
}

/** Applies a streaming delta. Out-of-order or overlapping deltas are reconciled by offset. */
export function applyLive(l: Live): void {
  let s = liveText.get(l.messageId);
  if (!s) {
    s = signal("");
    liveText.set(l.messageId, s);
  }
  const cur = s.value;
  if (l.offset === cur.length) {
    s.value = cur + l.delta;
  } else if (l.offset < cur.length) {
    // Overlap (a replayed delta): append only the part we have not seen.
    const end = l.offset + l.delta.length;
    if (end > cur.length) s.value = cur + l.delta.slice(cur.length - l.offset);
  }
  // offset > length: a gap. Keep what we have; the journaled message fills it in.
}

/** Adds older messages (history paging) before the cached ones, skipping duplicates. */
export function prependHistory(agentId: string, msgs: Message[]): void {
  const list = messages.value.get(agentId) ?? [];
  const have = new Set(list.map((m) => m.id));
  const older = msgs.filter((m) => !have.has(m.id)).sort((a, b) => timeOf(a) - timeOf(b));
  if (older.length === 0) return;
  setList(agentId, [...older, ...list]);
}

export function setStatus(agentId: string, text: string): void {
  if ((status.value.get(agentId) ?? "") === text) return;
  const next = new Map(status.value);
  next.set(agentId, text);
  status.value = next;
}

export function upsertAgent(a: Agent): void {
  const next = new Map(agents.value);
  next.set(a.id, a);
  agents.value = next;
  setStatus(a.id, a.status);
}

/** Replaces the whole agent list (a snapshot); agents not in it are dropped. */
export function replaceAgents(list: Agent[]): void {
  agents.value = new Map(list.map((a) => [a.id, a]));
  status.value = new Map(list.map((a) => [a.id, a.status]));
}
