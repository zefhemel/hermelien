// In-memory chat state as signals. Fine-grained: a streaming delta updates only
// that message's `liveText` signal, and a status change touches only `status`,
// so neither re-renders the list.

import { signal, type Signal } from "@preact/signals";
import type {
  Agent,
  AnswerFrame,
  AnswerResult,
  AckFrame,
  ApprovalChoice,
  Live,
  Message,
  Prompt,
  QueueAction,
  QueueActionFrame,
  QuestionAnswer,
  Task,
  TaskAction,
  TaskActionFrame,
} from "../protocol";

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
  promptSignals.clear();
  taskSignals.clear();
  upNextSignals.clear();
  requester = null;
}

function timeOf(m: Message): number {
  const t = Date.parse(m.createdAt);
  return Number.isFinite(t) ? t : 0;
}

function setList(agentId: string, list: Message[]): void {
  const next = new Map(messages.value);
  next.set(agentId, list);
  messages.value = next;
  const waiting = upNextSignals.get(agentId);
  if (waiting) waiting.value = waitingOf(list);
}

const upNextSignals: Map<string, Signal<Message[]>> = new Map();

const waitingOf = (list: Message[]): Message[] =>
  list.filter((m) => m.role === "user" && (m.state === "queued" || m.state === "steering"));

/**
 * An agent's waiting messages (user messages Hermes holds in its queue, or is
 * handing to the running reply), oldest first. They are not in the timeline;
 * the up next tray shows them. Replaced on every change.
 */
export function upNext(agentId: string): Signal<Message[]> {
  let s = upNextSignals.get(agentId);
  if (!s) {
    s = signal(waitingOf(messages.value.get(agentId) ?? []));
    upNextSignals.set(agentId, s);
  }
  return s;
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

// ---- Prompts and tasks -------------------------------------------------------

const promptSignals: Map<string, Signal<Prompt[]>> = new Map();
const taskSignals: Map<string, Signal<Task[]>> = new Map();

function signalFor<T>(map: Map<string, Signal<T[]>>, agentId: string): Signal<T[]> {
  let s = map.get(agentId);
  if (!s) {
    s = signal<T[]>([]);
    map.set(agentId, s);
  }
  return s;
}

/** An agent's prompts (open and closed), oldest first. Replaced on every change. */
export function prompts(agentId: string): Signal<Prompt[]> {
  return signalFor(promptSignals, agentId);
}

/** An agent's background tasks, oldest first. Replaced on every change. */
export function tasks(agentId: string): Signal<Task[]> {
  return signalFor(taskSignals, agentId);
}

const ms = (t: string | undefined) => {
  const v = t ? Date.parse(t) : NaN;
  return Number.isFinite(v) ? v : 0;
};
const byCreated = (a: Prompt, b: Prompt) => ms(a.createdAt) - ms(b.createdAt);
const byStarted = (a: Task, b: Task) => ms(a.startedAt) - ms(b.startedAt);

function upsertInto<T extends { id: string }>(sig: Signal<T[]>, item: T, order: (a: T, b: T) => number): void {
  const list = sig.value.filter((x) => x.id !== item.id);
  list.push(item);
  list.sort(order);
  sig.value = list;
}

export function hydratePrompts(agentId: string, list: Prompt[]): void {
  prompts(agentId).value = [...list].sort(byCreated);
}

export function hydrateTasks(agentId: string, list: Task[]): void {
  tasks(agentId).value = [...list].sort(byStarted);
}

export function upsertPrompt(p: Prompt): void {
  upsertInto(prompts(p.agentId), p, byCreated);
}

export function upsertTask(t: Task): void {
  upsertInto(tasks(t.agentId), t, byStarted);
}

/** Every agent with prompts or tasks in memory. */
export function promptAgents(): string[] {
  return [...new Set([...promptSignals.keys(), ...taskSignals.keys()])];
}

// ---- Answers and task actions ------------------------------------------------

/** What the connection offers for frames that are acked by clientId. */
export type Requester = (f: AnswerFrame | TaskActionFrame | QueueActionFrame) => Promise<AckFrame>;

let requester: Requester | null = null;

/** Set by the sync connection while it exists. */
export function setRequester(r: Requester): void {
  requester = r;
}

/** Called by a connection that closes; a newer connection's requester stays. */
export function releaseRequester(r: Requester): void {
  if (requester === r) requester = null;
}

export const OFFLINE_COPY = "You're offline";

function newClientId(): string {
  const c = globalThis.crypto;
  if (c?.randomUUID) return c.randomUUID();
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

const APPROVAL_SUMMARY: Record<ApprovalChoice, string> = {
  once: "Allowed once",
  always: "Always allowed",
  deny: "Not allowed",
};

/** The summary the server journals for an answer (see internal/translate). */
export function answerSummary(p: Prompt, a: { choice?: ApprovalChoice; answers?: QuestionAnswer[] }): string {
  if (a.choice) return APPROVAL_SUMMARY[a.choice];
  const byId = new Map((a.answers ?? []).map((x) => [x.questionId, x]));
  return (p.questions ?? [])
    .map((q) => {
      const x = byId.get(q.id);
      if (!x || x.skipped) return "skipped";
      const other = x.other?.trim() ?? "";
      // A single-choice question with free text sends Hermes the text only.
      if (!q.multi && other) return other;
      return [...(x.choices ?? []), ...(other ? [other] : [])].join(", ");
    })
    .join("; ");
}

/**
 * Answers a prompt. Resolves with Hermes's result once the server acks;
 * rejects with a message fit to show (offline, or the server's error), in
 * which case the prompt stays open. Answers are never queued while offline.
 */
export async function answerPrompt(
  p: Prompt,
  a: { choice?: ApprovalChoice; answers?: QuestionAnswer[] },
): Promise<AnswerResult> {
  if (!requester) throw new Error(OFFLINE_COPY);
  const frame: AnswerFrame = { t: "answer", clientId: newClientId(), promptId: p.id, agentId: p.agentId };
  if (a.choice) frame.choice = a.choice;
  else frame.answers = a.answers ?? [];
  const ack = await requester(frame);
  const result = (ack.result ?? "resolved") as AnswerResult;
  // The journaled prompt usually arrives before the ack; if it hasn't, show
  // the outcome now (the journaled copy replaces this one when it comes).
  const cur = prompts(p.agentId).value.find((x) => x.id === p.id);
  if (cur && cur.state === "open") {
    upsertPrompt(
      result === "resolved"
        ? { ...cur, state: "answered", answer: answerSummary(cur, a) }
        : { ...cur, state: result === "expired" ? "expired" : "answered_elsewhere" },
    );
  }
  return result;
}

/** Stops or steers a task. Rejects with a message fit to show. */
export async function taskAction(t: Task, action: TaskAction, text?: string): Promise<void> {
  if (!requester) throw new Error(OFFLINE_COPY);
  const frame: TaskActionFrame = { t: "task", clientId: newClientId(), taskId: t.id, agentId: t.agentId, action };
  if (action === "steer") frame.text = text ?? "";
  await requester(frame);
}

/**
 * Steers or cancels a waiting message. Rejects with a message fit to show
 * (offline, or the server's refusal). The state change arrives as an ordinary
 * message upsert; nothing is resent after a reconnect.
 */
export async function queueAction(m: Message, action: QueueAction): Promise<void> {
  if (!requester) throw new Error(OFFLINE_COPY);
  const frame: QueueActionFrame = { t: "queueAction", clientId: newClientId(), agentId: m.agentId, messageId: m.id, action };
  const ack = await requester(frame);
  // Hermes's refusals come as the ack's result (the server's error frame
  // after it finds nothing left to settle). "gone": nothing to do any more.
  const refusal = QUEUE_REFUSAL_COPY[ack.result ?? ""];
  if (refusal) throw new Error(refusal);
}

/** What a queue action's refused result says (the server's copy, actions.go). */
const QUEUE_REFUSAL_COPY: Record<string, string> = {
  started: "It already started.",
  unavailable: "It can't take that right now.",
};
