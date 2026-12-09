// In-memory chat state as signals. Fine-grained: a streaming delta updates only
// that message's `liveText` signal, and a status change touches only `status`,
// so neither re-renders the list.
//
// Per-chat state is keyed by chat key (model.ts chatKey): the agent id for
// the Bot Chat, `agentId/sessionId` for another chat.

import { computed, signal, type ReadonlySignal, type Signal } from "@preact/signals";
import { chatKey, isWaitingMessage, keyOf } from "../model";
import type { Agent, ChatClosedFrame, Live, Message, Prompt, SessionsChangedFrame, Task } from "../protocol";
import { timeOf } from "../time";
import { lastShown } from "../chat/timeline";
import { replaceOptimistic } from "./apply";

/** Messages per chat, oldest first. Replaced (never mutated) on every change. */
export const messages: Signal<Map<string, Message[]>> = signal(new Map());

/** Text so far of each streaming message, keyed by message id. */
export const liveText: Map<string, Signal<string>> = new Map();
/** `liveText.size`, as a signal; kept in step by setLive / deleteLive. */
const liveCount = signal(0);

/** A reply is streaming in (the update machinery waits for it to end). */
export const streaming: ReadonlySignal<boolean> = computed(() => liveCount.value > 0);

function setLive(id: string, s: Signal<string>): void {
  liveText.set(id, s);
  liveCount.value = liveText.size;
}

function deleteLive(id: string): void {
  liveText.delete(id);
  liveCount.value = liveText.size;
}

/** Agent status line ("Thinking…", "Typing…", "") per chat. */
export const status: Signal<Map<string, string>> = signal(new Map());

/** The chat each agent shows, by agent id: a session id, or "" (or none) for the Bot Chat. */
export const visibleChat: Signal<Map<string, string>> = signal(new Map());

/** The key of the chat shown for an agent. */
export const currentChatKey = (agentId: string) => chatKey(agentId, visibleChat.value.get(agentId));

/** The agent shown: lastAgent at boot (main.tsx), then chats/switch.ts. */
export const currentAgent = signal("default");

/** The navigation menu (src/chats/) is open: a sidebar on wide screens, an overlay otherwise. */
export const menuOpen = signal(false);

/**
 * The last sessionsChanged or chatClosed frame (sync/connection.ts), for the
 * chats chunk: the menu refetches that agent's chats, and a closed chat that
 * is shown goes home (chats/switch.ts).
 */
export const chatsFrame: Signal<SessionsChangedFrame | ChatClosedFrame | null> = signal(null);

export const agents: Signal<Map<string, Agent>> = signal(new Map());

/**
 * Chats we're waiting on for a reply, with the time the user sent. Set when
 * this device sends; cleared when the agent's reply starts or after a timeout.
 * Drives the typing indicator before Hermes has said anything.
 */
export const awaitingReply: Signal<Map<string, number>> = signal(new Map());
export const AWAIT_TIMEOUT_MS = 90_000;

export function markAwaiting(chat: string, now = Date.now()): void {
  const next = new Map(awaitingReply.value);
  next.set(chat, now);
  awaitingReply.value = next;
  setTimeout(() => {
    if (awaitingReply.value.get(chat) === now) clearAwaiting(chat);
  }, AWAIT_TIMEOUT_MS);
}

export function clearAwaiting(chat: string): void {
  if (!awaitingReply.value.has(chat)) return;
  const next = new Map(awaitingReply.value);
  next.delete(chat);
  awaitingReply.value = next;
}

export type ConnectionState = "connecting" | "online" | "offline";
/** Sync connection state, for the "will send when online" hint. */
export const connection: Signal<ConnectionState> = signal("connecting");

/** A request to scroll the chat to a card (Activity, a notification); `n` counts requests, so a repeat still jumps. */
export const jumpRequest: Signal<{ id: string; n: number } | undefined> = signal(undefined);

export function requestJump(id: string): void {
  jumpRequest.value = { id, n: (jumpRequest.value?.n ?? 0) + 1 };
}

/** Clears all state (tests, or switching to a fresh cache). */
export function resetChat(): void {
  messages.value = new Map();
  liveText.clear();
  liveCount.value = 0;
  awaitingReply.value = new Map();
  status.value = new Map();
  visibleChat.value = new Map();
  agents.value = new Map();
  connection.value = "connecting";
  jumpRequest.value = undefined;
  promptSignals.clear();
  taskSignals.clear();
  upNextSignals.clear();
  typingSignals.clear();
  typingHeld.clear();
}

function setList(chat: string, list: Message[]): void {
  const next = new Map(messages.value);
  next.set(chat, list);
  messages.value = next;
  const waiting = upNextSignals.get(chat);
  if (waiting) waiting.value = waitingOf(list);
}

const upNextSignals: Map<string, Signal<Message[]>> = new Map();

const waitingOf = (list: Message[]): Message[] => list.filter(isWaitingMessage);

/**
 * A chat's waiting messages (user messages Hermes holds in its queue, or is
 * handing to the running reply), oldest first. They are not in the timeline;
 * the up next tray shows them. Replaced on every change.
 */
export function upNext(chat: string): Signal<Message[]> {
  let s = upNextSignals.get(chat);
  if (!s) {
    s = signal(waitingOf(messages.value.get(chat) ?? []));
    upNextSignals.set(chat, s);
  }
  return s;
}

/** Replaces a chat's list with messages loaded from the cache. */
export function hydrate(chat: string, msgs: Message[]): void {
  setList(chat, [...msgs]);
  for (const m of msgs) syncLive(m);
}

/** Keeps `liveText` in step with a message's journaled state. */
function syncLive(m: Message): void {
  if (m.state === "streaming") {
    const s = liveText.get(m.id);
    if (!s) setLive(m.id, signal(m.text));
    else if (m.text.length > s.value.length) s.value = m.text;
  } else {
    deleteLive(m.id);
  }
}

/**
 * Inserts or replaces a message by id. A server message carrying a clientId
 * replaces the optimistic copy stored under that clientId.
 */
export function upsert(msg: Message): void {
  const chat = keyOf(msg);
  setList(chat, replaceOptimistic(messages.value.get(chat) ?? [], msg));
  syncLive(msg);
  // An agent notice (a summarized-history marker) is no reply.
  if (msg.role === "agent" && !msg.kind) clearAwaiting(chat);
}

/** Applies a streaming delta. Out-of-order or overlapping deltas are reconciled by offset. */
export function applyLive(l: Live): void {
  let s = liveText.get(l.messageId);
  if (!s) {
    s = signal("");
    setLive(l.messageId, s);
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

// ---- Typing indicator --------------------------------------------------------

/** How long the typing indicator holds on after the status goes quiet. */
export const TYPING_HOLD_MS = 60_000;

const typingSignals: Map<string, ReadonlySignal<string | null>> = new Map();
/** Per chat: the message the indicator was first shown after, and when. */
const typingHeld: Map<string, { id: string; since: number }> = new Map();
/** Bumped when a hold runs out, so typingAfter re-evaluates. */
const typingExpired = signal(0);

/**
 * The id of the message the typing indicator follows, or null for none: the
 * newest message the chat shows is the user's (not failed), no reply after it
 * ended silent, and a reply is awaited or the agent has a status. Once shown
 * for a message, it stays until the reply arrives or TYPING_HOLD_MS pass, so
 * a flickering status can't add and remove a row.
 */
export function typingAfter(chat: string): ReadonlySignal<string | null> {
  let s = typingSignals.get(chat);
  if (!s) {
    s = computed(() => {
      void typingExpired.value;
      const list = messages.value.get(chat) ?? [];
      // A waiting message is in the tray, not the chat.
      const last = lastShown(list);
      if (!last || last.role !== "user" || last.state === "failed") return null;
      // A reply that ended silent is hidden, but it answered.
      if (list.slice(list.indexOf(last)).some((m) => m.state === "silent")) return null;
      const waiting = awaitingReply.value.has(chat) || (status.value.get(chat) ?? "") !== "";
      let held = typingHeld.get(chat);
      if (waiting && held?.id !== last.id) typingHeld.set(chat, (held = { id: last.id, since: Date.now() }));
      if (held?.id !== last.id) return null;
      if (waiting) return last.id;
      const left = held.since + TYPING_HOLD_MS - Date.now();
      if (left <= 0) return null;
      setTimeout(() => typingExpired.value++, left);
      return last.id;
    });
    typingSignals.set(chat, s);
  }
  return s;
}

/**
 * Adds messages (cached ones, a history page) to a chat's list in time
 * order, skipping the ones it has: those stay as they are.
 */
export function mergeMessages(chat: string, msgs: readonly Message[]): void {
  const list = messages.value.get(chat) ?? [];
  const have = new Set(list.map((m) => m.id));
  const added = msgs.filter((m) => !have.has(m.id));
  if (added.length === 0) return;
  // Stable: what's added goes before what's there at the same time.
  setList(chat, [...added, ...list].sort((a, b) => timeOf(a.createdAt) - timeOf(b.createdAt)));
  for (const m of added) syncLive(m);
}

export function setStatus(chat: string, text: string): void {
  if ((status.value.get(chat) ?? "") === text) return;
  const next = new Map(status.value);
  next.set(chat, text);
  status.value = next;
}

export function upsertAgent(a: Agent): void {
  const next = new Map(agents.value);
  next.set(a.id, a);
  agents.value = next;
  setStatus(a.id, a.status);
}

/** Replaces the whole agent list (a snapshot); agents not in it are dropped, and so are other chats' statuses. */
export function replaceAgents(list: Agent[]): void {
  agents.value = new Map(list.map((a) => [a.id, a]));
  status.value = new Map(list.map((a) => [a.id, a.status]));
}

// ---- Prompts and tasks -------------------------------------------------------

const promptSignals: Map<string, Signal<Prompt[]>> = new Map();
const taskSignals: Map<string, Signal<Task[]>> = new Map();

function signalFor<T>(map: Map<string, Signal<T[]>>, chat: string): Signal<T[]> {
  let s = map.get(chat);
  if (!s) {
    s = signal<T[]>([]);
    map.set(chat, s);
  }
  return s;
}

/** A chat's prompts (open and closed), oldest first. Replaced on every change. */
export function prompts(chat: string): Signal<Prompt[]> {
  return signalFor(promptSignals, chat);
}

/** A chat's background tasks, oldest first. Replaced on every change. */
export function tasks(chat: string): Signal<Task[]> {
  return signalFor(taskSignals, chat);
}

const byCreated = (a: Prompt, b: Prompt) => timeOf(a.createdAt) - timeOf(b.createdAt);
const byStarted = (a: Task, b: Task) => timeOf(a.startedAt) - timeOf(b.startedAt);

function upsertInto<T extends { id: string }>(sig: Signal<T[]>, item: T, order: (a: T, b: T) => number): void {
  const list = sig.value.filter((x) => x.id !== item.id);
  list.push(item);
  list.sort(order);
  sig.value = list;
}

export function hydratePrompts(chat: string, list: Prompt[]): void {
  prompts(chat).value = [...list].sort(byCreated);
}

export function hydrateTasks(chat: string, list: Task[]): void {
  tasks(chat).value = [...list].sort(byStarted);
}

export function upsertPrompt(p: Prompt): void {
  upsertInto(prompts(keyOf(p)), p, byCreated);
}

export function upsertTask(t: Task): void {
  upsertInto(tasks(keyOf(t)), t, byStarted);
}

/** Every chat with prompts or tasks in memory, by chat key. */
export function promptChats(): string[] {
  return [...new Set([...promptSignals.keys(), ...taskSignals.keys()])];
}
