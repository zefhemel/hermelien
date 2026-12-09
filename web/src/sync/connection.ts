// Client sync connection: one WebSocket per open client.
//
// On open it sends `hello{cursor}`, then flushes the outbox in order. The
// server replies with the events since the cursor (or a snapshot when the
// cursor predates its compacted journal) and then streams live. Every frame is
// applied to IndexedDB first and then to the in-memory store, strictly in
// arrival order. Without IndexedDB (some private modes) the cursor and the
// outbox live in memory instead, for as long as the page is open.
//
// Each attempt gets its own SyncSocket (sync/socket.ts), which owns the
// per-socket state. A socket can die without closing (a phone tab suspended in
// the background keeps a dead one). On wake (visible again, back online) and
// every so often while visible, an open socket is pinged; one that stays
// silent is replaced.
//
// The hello says this client speaks chats, and a view frame says which chat
// it shows: after the hello, and again on every switch (store/chat.ts
// currentAgent and visibleChat).

import { computed, effect } from "@preact/signals";
import type {
  AckFrame,
  AnswerFrame,
  AnswerResult,
  Event,
  Message,
  Prompt,
  QueueResult,
  SendFrame,
  ServerFrame,
  Snapshot,
  Task,
  QueueActionFrame,
  TaskActionFrame,
  ViewFrame,
} from "../protocol";
import { keyOf } from "../model";
import { ANSWER_RESULTS, MAX_SEND_BYTES, parseServerFrame, QUEUE_RESULTS } from "../protocol";
import { applied, applyAck, failSend, replaceOptimistic, type Applied } from "../store/apply";
import {
  ackOutbox,
  applyEvents,
  applySnapshot,
  failOutbox,
  getCursor,
  getOutbox,
  loadPrompts,
  loadRecent,
  loadTasks,
  putOutbox,
  type DB,
  type OutboxItem,
} from "../store/db";
import {
  applyLive,
  chatsFrame,
  currentAgent,
  currentChatKey,
  markAwaiting,
  connection as connectionState,
  hydrate,
  hydratePrompts,
  hydrateTasks,
  messages,
  promptChats,
  replaceAgents,
  setStatus,
  status,
  upsert,
  upsertAgent,
  upsertPrompt,
  upsertTask,
  type ConnectionState,
} from "../store/chat";
import { newClientId, SyncError } from "./actions";
import { SyncSocket } from "./socket";

export interface ConnectOptions {
  url: string;
  /** The IndexedDB cache; null when IndexedDB is unavailable. */
  db: DB | null;
  onFrame?: (f: ServerFrame) => void;
  /** WebSocket constructor (tests inject a mock). */
  WebSocket?: typeof WebSocket;
  minDelayMs?: number;
  maxDelayMs?: number;
  /**
   * A socket closed without ever opening (the server is down, or refused the
   * upgrade, e.g. 401 without a login session: browsers don't show the status).
   * The app asks /api/session which one it was.
   */
  onRejected?: () => void;
  /** The socket opened again after having been open before (the app checks for an update). */
  onReconnect?: () => void;
  /** How long a pinged socket may stay silent before it is replaced. */
  pongTimeoutMs?: number;
  /** While visible, an open socket silent for this long is pinged. */
  heartbeatMs?: number;
}

/** What a store holds for a chat (by chat key) after a snapshot, to hydrate the in-memory chat from. */
interface Cache {
  recent(chat: string, n: number): Promise<Message[]>;
  prompts(chat: string): Promise<Prompt[]>;
  tasks(chat: string): Promise<Task[]>;
}

/**
 * What the connection keeps across reconnects: IndexedDB, or memory without
 * it. Mutators return what they wrote, for the in-memory chat to upsert.
 */
interface SyncStore {
  getCursor(): Promise<number>;
  getOutbox(): Promise<OutboxItem[]>;
  putOutbox(m: Message): Promise<void>;
  /** The failed message, or null if it was not in the outbox. */
  failOutbox(clientId: string): Promise<Message | null>;
  applyEvents(events: Event[], cursor: number): Promise<Applied>;
  applySnapshot(s: Snapshot): Promise<Cache>;
  /** The acked message, or null for a duplicate/unknown ack. */
  ackOutbox(clientId: string, messageId: string): Promise<Message | null>;
}

function idbStore(db: DB): SyncStore {
  const cache: Cache = {
    recent: (a, n) => loadRecent(db, a, n),
    prompts: (a) => loadPrompts(db, a),
    tasks: (a) => loadTasks(db, a),
  };
  return {
    getCursor: () => getCursor(db),
    getOutbox: () => getOutbox(db),
    putOutbox: (m) => putOutbox(db, m),
    failOutbox: (id) => failOutbox(db, id),
    applyEvents: (e, c) => applyEvents(db, e, c),
    applySnapshot: (s) => applySnapshot(db, s).then(() => cache),
    ackOutbox: (c, m) => ackOutbox(db, c, m),
  };
}

/**
 * No IndexedDB: only the cursor and the outbox, in memory; the chat itself is
 * the in-memory store, and `shown` reads a message from it.
 */
function memoryStore(shown: (chat: string, id: string) => Message | undefined): SyncStore {
  let cursor = 0;
  let n = 0;
  const outbox = new Map<string, OutboxItem & { msg: Message }>();
  const take = (clientId: string) => {
    const item = outbox.get(clientId);
    outbox.delete(clientId);
    return item;
  };
  return {
    getCursor: async () => cursor,
    getOutbox: async () => [...outbox.values()].sort((a, b) => a.n - b.n),
    putOutbox: async (m) => {
      const clientId = m.clientId!;
      const { agentId, sessionId, text, createdAt } = m;
      outbox.set(clientId, { clientId, agentId, sessionId, text, createdAt, n: ++n, msg: m });
    },
    failOutbox: async (clientId) => {
      const item = take(clientId);
      return item ? failSend(item.msg) : null;
    },
    applyEvents: async (e, c) => {
      cursor = c;
      return applied(e);
    },
    applySnapshot: async (s) => {
      cursor = s.cursor;
      // The snapshot, plus the sends still waiting in the outbox.
      const mine = <T extends { agentId: string; sessionId?: string }>(list: T[], chat: string) =>
        list.filter((x) => keyOf(x) === chat);
      return {
        recent: async (chat, max) =>
          // Server copies after the optimistic ones, which they replace (as in IndexedDB).
          [...mine([...outbox.values()].map((o) => o.msg), chat), ...mine(s.messages, chat)]
            .reduce<Message[]>(replaceOptimistic, [])
            .slice(-max),
        prompts: async (chat) => mine(s.prompts, chat),
        tasks: async (chat) => mine(s.tasks, chat),
      };
    },
    ackOutbox: async (clientId, messageId) => {
      const item = take(clientId);
      // As in IndexedDB: the server's copy (journaled before the ack, maybe
      // queued or failed) when there is one, else the optimistic copy.
      return item ? applyAck({ ...(shown(keyOf(item.msg), messageId) ?? item.msg), clientId }, messageId) : null;
    },
  };
}

/** Whether a message's text is too long for the server to take. */
function tooLong(text: string): boolean {
  // Cheap bound first: UTF-8 is at most 3 bytes per UTF-16 unit.
  return text.length * 3 > MAX_SEND_BYTES && new TextEncoder().encode(text).length > MAX_SEND_BYTES;
}

export interface Connection {
  /** Sends a message to a chat (by chat key) optimistically; it is queued in the outbox until acked. */
  send(chat: string, text: string): Message;
  /**
   * Resends a failed user message under its original clientId; the server
   * retries a failed send once per clientId. Other messages are ignored.
   */
  retry(msg: Message): void;
  /**
   * Sends an answer, task action or queue action and resolves with its result,
   * or rejects with a SyncError. Never queued: it fails at once while offline. If
   * the socket drops before the ack, it is resent (same clientId, so the
   * server handles it once) when the connection comes back, until it times out.
   */
  request(f: AnswerFrame): Promise<AnswerResult>;
  request(f: QueueActionFrame): Promise<QueueResult>;
  request(f: TaskActionFrame): Promise<void>;
  /** Reconnects now if not connected (e.g. the app became visible). */
  wake(): void;
  close(): void;
  /** What the user sees (online / connecting / offline). */
  readonly state: ConnectionState;
  readonly phase: ConnectionPhase;
}

/**
 * Where the connection is: a socket opening, a socket open, waiting to retry
 * with no socket, or closed for good.
 */
export type ConnectionPhase = "connecting" | "open" | "backoff" | "closed";

/** How long an answer or task action may wait for its ack. */
export const REQUEST_TIMEOUT_MS = 30_000;

type RequestFrame = AnswerFrame | TaskActionFrame | QueueActionFrame;

interface PendingRequest {
  frame: RequestFrame;
  resolve: (result: AckFrame["result"]) => void;
  reject: (e: Error) => void;
  timer: ReturnType<typeof setTimeout>;
}

/** How many cached messages a chat holds in memory (the IndexedDB purge keeps 2000). */
export const CACHED_MESSAGES = 2000;

/** The send frame of an outbox item, or of the message itself (which has its clientId). */
const sendFrame = (o: Pick<Message, "clientId" | "agentId" | "sessionId" | "text">): SendFrame => ({
  t: "send",
  clientId: o.clientId!,
  agentId: o.agentId,
  sessionId: o.sessionId,
  text: o.text,
});

/** The view frame for a chat key. */
const viewFrame = (chat: string): ViewFrame => {
  const [agentId, sessionId] = chat.split("/");
  return { t: "view", agentId, sessionId };
};

export function createConnection(opts: ConnectOptions): Connection {
  const { url } = opts;
  const store = opts.db
    ? idbStore(opts.db)
    : memoryStore((chat, id) => messages.value.get(chat)?.find((m) => m.id === id));
  const WS = opts.WebSocket ?? WebSocket;
  const minDelay = opts.minDelayMs ?? 500;
  const maxDelay = opts.maxDelayMs ?? 15_000;
  const pongTimeout = opts.pongTimeoutMs ?? 5_000;
  const heartbeat = opts.heartbeatMs ?? 25_000;

  let phase: ConnectionPhase = "connecting";
  /** The current socket; null while backing off (or closed). */
  let socket: SyncSocket | null = null;
  let attempts = 0;
  let everOpened = false;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const now = () => Date.now();
  let lastHeard = now();
  /** Answers and task actions waiting for their ack, by clientId. */
  const pending = new Map<string, PendingRequest>();
  const settle = (clientId: string): PendingRequest | undefined => {
    const p = pending.get(clientId);
    if (p) {
      pending.delete(clientId);
      clearTimeout(p.timer);
    }
    return p;
  };

  // All DB work runs through one queue, so frames apply in order and the hello
  // cursor reflects every frame received before the reconnect.
  let queue: Promise<unknown> = Promise.resolve();
  const enqueue = (fn: () => Promise<void> | void) => {
    queue = queue.then(fn).catch((err) => {
      console.error("hermelien sync:", err);
    });
  };

  const setState = (s: ConnectionState) => {
    connectionState.value = s;
  };

  const open = () => {
    if (phase === "closed") return;
    clearTimeout(retryTimer);
    retryTimer = undefined;
    if (!everOpened || attempts === 0) setState("connecting");
    let s: SyncSocket;
    try {
      s = new SyncSocket(WS, url, {
        onOpen: () => {
          phase = "open";
          const reconnected = everOpened;
          attempts = 0;
          everOpened = true;
          setState("online");
          if (reconnected) opts.onReconnect?.();
          enqueue(async () => {
            if (!s.open) return;
            const cursor = await store.getCursor();
            const outbox = await store.getOutbox();
            // Then answers and stops the old socket may not have delivered
            // (steers were given up when it closed). Ones already sent here are skipped.
            s.hello(cursor, [viewFrame(shown.peek()), ...outbox.map(sendFrame), ...[...pending.values()].map((p) => p.frame)], visible());
          });
        },
        onMessage: (data) => {
          lastHeard = now();
          receive(data);
        },
        onClose: (opened) => {
          // Only the current socket gets here: a socket is replaced only
          // after it closed (here) or was closed by dropSocket(), and a closed
          // SyncSocket is disposed and calls no handler again. So this never
          // clears a newer socket.
          socket = null;
          setState("offline");
          giveUpSteers();
          scheduleRetry();
          if (!opened) opts.onRejected?.();
        },
        onSilent: () => {
          setState("offline");
          attempts = 0;
          dropSocket();
        },
      });
    } catch {
      scheduleRetry();
      return;
    }
    socket = s;
    phase = "connecting";
  };

  const receive = (data: string) => {
    let raw: unknown;
    try {
      raw = JSON.parse(data);
    } catch {
      return;
    }
    const f = parseServerFrame(raw);
    if (!f) return;
    if (f.t === "live") {
      // Not journaled: apply straight away, no DB round trip per token.
      applyLive(f);
      opts.onFrame?.(f);
      return;
    }
    enqueue(() => handle(f));
  };

  const scheduleRetry = () => {
    if (phase === "closed") return;
    phase = "backoff";
    if (retryTimer !== undefined) return;
    const base = Math.min(maxDelay, minDelay * 2 ** attempts);
    attempts++;
    const delay = Math.min(maxDelay, base * (0.8 + Math.random() * 0.4));
    retryTimer = setTimeout(() => {
      retryTimer = undefined;
      open();
    }, delay);
  };

  const handle = async (f: ServerFrame) => {
    switch (f.t) {
      case "events": {
        const out = await store.applyEvents(f.events, f.cursor);
        for (const m of out.messages) upsert(m);
        for (const a of out.agents) upsertAgent(a);
        for (const [id, s] of out.statuses) setStatus(id, s);
        for (const p of out.prompts) upsertPrompt(p);
        for (const t of out.tasks) upsertTask(t);
        break;
      }
      case "snapshot": {
        const cache = await store.applySnapshot(f);
        replaceAgents(f.agents);
        // By chat key: every chat in memory or in the snapshot, and each agent's Bot Chat.
        const ids = new Set([...messages.value.keys(), ...f.agents.map((a) => a.id), ...f.messages.map(keyOf)]);
        for (const id of ids) hydrate(id, await cache.recent(id, CACHED_MESSAGES));
        const withCards = new Set([...ids, ...promptChats(), ...f.prompts.map(keyOf), ...f.tasks.map(keyOf)]);
        for (const id of withCards) {
          hydratePrompts(id, await cache.prompts(id));
          hydrateTasks(id, await cache.tasks(id));
        }
        break;
      }
      case "ack": {
        // Events before the ack are applied by now (frames run in order).
        const p = settle(f.clientId);
        if (p) {
          p.resolve(f.result);
          break;
        }
        const acked = await store.ackOutbox(f.clientId, f.messageId);
        if (acked) upsert(acked);
        break;
      }
      case "error": {
        if (!f.clientId) break;
        const p = settle(f.clientId);
        if (p) {
          p.reject(new SyncError("refused", f.message));
          break;
        }
        // A send the server refused (too long, malformed): it fails, and
        // leaves the outbox so it is not resent on every reconnect.
        const failed = await store.failOutbox(f.clientId);
        if (failed) upsert(failed);
        break;
      }
      case "sessionsChanged":
      case "chatClosed":
        chatsFrame.value = f;
        break;
      case "live":
      case "pong":
        break;
    }
    opts.onFrame?.(f);
  };

  /** Drops the current socket (it may hang rather than close) and retries. */
  const dropSocket = () => {
    if (!socket) return;
    const s = socket;
    socket = null;
    s.close();
    giveUpSteers();
    scheduleRetry();
  };

  /** Pings an open socket; if nothing comes back in time, it is dead: replace it. */
  const probe = () => {
    if (phase === "closed" || !socket) return;
    if (!socket.ping(pongTimeout)) {
      dropSocket();
      setState("offline");
    }
  };

  const onOnline = () => wake();
  const onOffline = () => {
    setState("offline");
    dropSocket();
  };
  // The server holds pushes for a visible page: tell it on every change.
  const onVisible = () => {
    socket?.visibility(visible());
    if (visible()) wake();
  };

  function wake() {
    if (phase === "closed") return;
    if (socket) {
      // It may have died silently while the page was away.
      probe();
      return;
    }
    attempts = 0;
    clearTimeout(retryTimer);
    retryTimer = undefined;
    open();
  }

  /** Adds (or removes) the listeners that wake or drop the socket. */
  const listen = (add: boolean) => {
    const m = add ? "addEventListener" : "removeEventListener";
    if (typeof window !== "undefined") {
      window[m]?.("online", onOnline);
      window[m]?.("offline", onOffline);
    }
    if (typeof document !== "undefined") document[m]?.("visibilitychange", onVisible);
  };
  listen(true);

  const visible = () => typeof document === "undefined" || document.visibilityState !== "hidden";
  const heartbeatTimer = setInterval(() => {
    if (visible() && now() - lastHeard >= heartbeat) probe();
  }, heartbeat);

  // The chat shown, sent on every switch (a computed: only when it changes).
  const shown = computed(() => currentChatKey(currentAgent.value));
  const unview = effect(() => {
    const f = viewFrame(shown.value);
    socket?.sendOnce(f);
  });

  open();

  /**
   * Steers and waiting-message actions still waiting when the socket drops are given up rather than
   * resent: unlike answers (and stops, which are harmless twice), the server
   * doesn't dedupe them by clientId, so a resend could steer twice.
   */
  function giveUpSteers(): void {
    for (const [id, p] of [...pending]) {
      const steer = p.frame.t === "task" && p.frame.action === "steer";
      if (steer || p.frame.t === "queueAction") settle(id)?.reject(new SyncError("timeout"));
    }
  }

  function request(f: AnswerFrame): Promise<AnswerResult>;
  function request(f: QueueActionFrame): Promise<QueueResult>;
  function request(f: TaskActionFrame): Promise<void>;
  function request(frame: RequestFrame): Promise<AnswerResult | QueueResult | void> {
    const s = socket;
    if (phase === "closed" || !s?.open) return Promise.reject(new SyncError("offline"));
    return new Promise<AnswerResult | QueueResult | void>((resolve, reject) => {
      const timer = setTimeout(() => {
        if (settle(frame.clientId)) reject(new SyncError("timeout"));
      }, REQUEST_TIMEOUT_MS);
      // An ack with no result: resolved / done. An answer ack with a result
      // that isn't an answer's counts as already resolved (shown as answered
      // elsewhere, as an unknown result always was); a queue ack's, as done.
      const result = (r: AckFrame["result"]) =>
        frame.t === "answer"
          ? ANSWER_RESULTS.find((x) => x === r) ?? (r ? "already_resolved" : "resolved")
          : frame.t === "queueAction"
            ? QUEUE_RESULTS.find((x) => x === r) ?? "done"
            : undefined;
      pending.set(frame.clientId, { frame, resolve: (r) => resolve(result(r)), reject, timer });
      // Sent now, so the flush after the hello skips it on this socket.
      if (!s.trySend(frame)) {
        settle(frame.clientId);
        reject(new SyncError("offline"));
      }
    });
  }

  return {
    request,
    send(chat: string, text: string): Message {
      const clientId = newClientId();
      const [agentId, sessionId] = chat.split("/");
      const msg: Message = {
        id: clientId,
        agentId,
        sessionId,
        clientId,
        role: "user",
        text,
        // Hermes holds a send made while the chat is busy; show it waiting.
        state: (status.value.get(chat) ?? "") !== "" ? "queued" : "sending",
        createdAt: new Date().toISOString(),
      };
      if (tooLong(text)) {
        // The server would refuse it; don't queue what can never be sent.
        const failed: Message = { ...msg, state: "failed" };
        upsert(failed);
        return failed;
      }
      upsert(msg);
      markAwaiting(chat);
      enqueue(async () => {
        await store.putOutbox(msg);
        socket?.sendOnce(sendFrame(msg));
      });
      return msg;
    },
    retry(msg: Message): void {
      const clientId = msg.clientId;
      if (msg.state !== "failed" || msg.role !== "user" || !clientId || tooLong(msg.text)) return;
      const next: Message = { ...msg, state: "sending" };
      upsert(next);
      enqueue(async () => {
        await store.putOutbox(next);
        // It was sent before, possibly on this very socket: send it again.
        socket?.resend(sendFrame(msg));
      });
    },
    wake,
    close() {
      phase = "closed";
      clearTimeout(retryTimer);
      clearInterval(heartbeatTimer);
      unview();
      for (const id of [...pending.keys()]) settle(id)?.reject(new SyncError("offline"));
      listen(false);
      const s = socket;
      socket = null;
      s?.close();
    },
    get state() {
      return connectionState.value;
    },
    get phase() {
      return phase;
    },
  };
}
