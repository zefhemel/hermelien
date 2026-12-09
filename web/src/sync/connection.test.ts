import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ClientFrame, Message, Prompt, ServerFrame, Task, WireMessage } from "../protocol";
import { getCursor, getOutbox, loadPrompts, loadRecent, loadTasks, openDB, type DB } from "../store/db";
import {
  agents,
  connection,
  hydratePrompts,
  messages,
  prompts,
  resetChat,
  chatsFrame,
  currentAgent,
  status,
  visibleChat,
  setStatus,
  tasks,
  upNext,
} from "../store/chat";
import { MAX_SEND_BYTES } from "../protocol";
import { errorCopy } from "../chat/copy";
import { answerPrompt, queueAction, taskAction } from "./cardActions";
import { createConnection, type Connection } from "./connection";

/** The copy the user would see for a failed request. */
const copyOf = (r: Promise<unknown>) =>
  r.then(
    () => "",
    (e: unknown) => errorCopy(e, "fallback"),
  );

class MockSocket {
  static instances: MockSocket[] = [];
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  readyState = MockSocket.CONNECTING;
  /** Frames sent, visibility and view frames left out (see wire). */
  sent: ClientFrame[] = [];
  /** Every frame sent, in order. */
  wire: ClientFrame[] = [];
  onopen: ((e: unknown) => void) | null = null;
  onclose: ((e: unknown) => void) | null = null;
  onerror: ((e: unknown) => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  url: string;
  constructor(url: string) {
    this.url = url;
    MockSocket.instances.push(this);
  }
  send(data: string) {
    if (this.readyState !== MockSocket.OPEN) throw new Error("not open");
    const f = JSON.parse(data) as ClientFrame;
    this.wire.push(f);
    if (f.t !== "visibility" && f.t !== "view") this.sent.push(f);
  }
  close() {
    if (this.readyState === MockSocket.CLOSED) return;
    this.readyState = MockSocket.CLOSED;
    this.onclose?.({});
  }
  // Test helpers.
  serverOpen() {
    this.readyState = MockSocket.OPEN;
    this.onopen?.({});
  }
  serverSend(f: ServerFrame) {
    this.onmessage?.({ data: JSON.stringify(f) });
  }
  serverDrop() {
    this.close();
  }
}

const last = () => MockSocket.instances[MockSocket.instances.length - 1];
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond: () => boolean | Promise<boolean>, what = "condition") {
  for (let i = 0; i < 200; i++) {
    if (await cond()) return;
    await tick(2);
  }
  throw new Error(`timed out waiting for ${what}`);
}

let db: DB;
let dbName = "";
let n = 0;
let conn: Connection | undefined;

beforeEach(async () => {
  MockSocket.instances = [];
  resetChat();
  currentAgent.value = "default";
  dbName = `hermelien-conn-${++n}`;
  db = await openDB(dbName);
});
afterEach(() => {
  conn?.close();
  conn = undefined;
  db.close();
  indexedDB.deleteDatabase(dbName);
});

function start() {
  conn = createConnection({
    url: "ws://test/ws",
    db,
    WebSocket: MockSocket as unknown as typeof WebSocket,
    minDelayMs: 1,
    maxDelayMs: 4,
  });
  return conn;
}

const sends = (s: MockSocket) => s.sent.filter((f) => f.t === "send");

describe("connection", () => {
  it("send while offline queues to outbox and flushes once on open", async () => {
    const c = start();
    expect(connection.value).not.toBe("online");
    const m1 = c.send("default", "first");
    const m2 = c.send("default", "second");
    expect(m1.state).toBe("sending");
    expect(m1.clientId).toBeTruthy();
    expect(messages.value.get("default")?.map((m) => m.text)).toEqual(["first", "second"]);

    await until(async () => (await getOutbox(db)).length === 2, "outbox");
    // Survives a reload: the optimistic messages are cached too.
    expect((await loadRecent(db, "default")).map((m) => m.text)).toEqual(["first", "second"]);

    const s = last();
    s.serverOpen();
    await until(() => sends(s).length === 2, "flush");
    expect(s.sent[0]).toEqual({ t: "hello", cursor: 0, features: ["chats"] });
    expect(sends(s).map((f) => f.t === "send" && f.text)).toEqual(["first", "second"]);
    expect(connection.value).toBe("online");

    await tick(10);
    expect(sends(s)).toHaveLength(2); // flushed exactly once

    s.serverSend({ t: "ack", clientId: m1.clientId!, messageId: "u1" });
    await until(async () => (await getOutbox(db)).length === 1, "ack deletes outbox row");
    expect((await getOutbox(db))[0].clientId).toBe(m2.clientId);
  });

  it("a send while the agent is busy starts queued, while idle sending", () => {
    const c = start();
    setStatus("default", "Thinking…");
    expect(c.send("default", "busy").state).toBe("queued");
    setStatus("default", "");
    expect(c.send("default", "idle").state).toBe("sending");
    expect(c.send("other", "unknown agent").state).toBe("sending");
  });

  it("duplicate ack does not duplicate message", async () => {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    const m = c.send("default", "hi");
    await until(() => sends(s).length === 1, "send");

    const ack: ServerFrame = { t: "ack", clientId: m.clientId!, messageId: "u-1" };
    const server: WireMessage = {
      id: "u-1",
      agentId: "default",
      clientId: m.clientId,
      role: "user",
      text: "hi",
      state: "complete",
      createdAt: new Date().toISOString(),
    };
    s.serverSend(ack);
    s.serverSend({
      t: "events",
      cursor: 3,
      events: [{ seq: 3, agentId: "default", type: "message.upserted", data: server }],
    });
    s.serverSend(ack);
    await until(async () => (await getCursor(db)) === 3, "events applied");
    await tick(10);

    expect(messages.value.get("default")?.map((x) => x.id)).toEqual(["u-1"]);
    expect((await loadRecent(db, "default")).map((x) => x.id)).toEqual(["u-1"]);
    expect(await getOutbox(db)).toHaveLength(0);
  });

  it("reconnect sends hello with last cursor", async () => {
    start();
    const s1 = last();
    s1.serverOpen();
    await until(() => s1.sent.length === 1, "hello");
    expect(s1.sent[0]).toEqual({ t: "hello", cursor: 0, features: ["chats"] });
    s1.serverSend({
      t: "events",
      cursor: 42,
      events: [
        {
          seq: 42,
          agentId: "default",
          type: "message.upserted",
          data: {
            id: "a1",
            agentId: "default",
            role: "agent",
            text: "pong",
            state: "complete",
            createdAt: new Date().toISOString(),
          },
        },
      ],
    });
    await until(async () => (await getCursor(db)) === 42, "cursor stored");
    s1.serverDrop();
    expect(connection.value).toBe("offline");

    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.length === 1, "hello 2");
    expect(s2.sent[0]).toEqual({ t: "hello", cursor: 42, features: ["chats"] });
    expect(messages.value.get("default")?.map((x) => x.text)).toEqual(["pong"]);
  });

  it("applies live deltas and snapshot frames to the store", async () => {
    start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    s.serverSend({ t: "live", agentId: "default", messageId: "a9", offset: 0, delta: "po" });
    s.serverSend({ t: "live", agentId: "default", messageId: "a9", offset: 2, delta: "ng" });
    const { liveText } = await import("../store/chat");
    await until(() => liveText.get("a9")?.value === "pong", "live text");

    const agent = (id: string) => ({ id, name: id, title: "", avatar: "", status: "", unread: 0 });
    s.serverSend({
      t: "events",
      cursor: 5,
      events: [{ seq: 5, agentId: "gone", type: "agent.upserted", data: agent("gone") }],
    });
    await until(() => agents.value.has("gone"), "agent added");

    s.serverSend({
      t: "snapshot",
      cursor: 900,
      agents: [agent("default")],
      messages: [
        {
          id: "s1",
          agentId: "default",
          role: "agent",
          text: "fresh",
          state: "complete",
          createdAt: new Date().toISOString(),
        },
      ],
      prompts: [],
      tasks: [],
    });
    await until(async () => (await getCursor(db)) === 900, "snapshot applied");
    await until(() => messages.value.get("default")?.[0]?.id === "s1", "store replaced");
    expect(messages.value.get("default")).toHaveLength(1);
    // Agents absent from the snapshot are dropped from memory too.
    expect([...agents.value.keys()]).toEqual(["default"]);
    expect(status.value.has("gone")).toBe(false);
  });
  it("retry resends a failed message with the same clientId", async () => {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    const m = c.send("default", "hi");
    await until(() => sends(s).length === 1, "send");

    const failed: WireMessage = {
      id: "u-1",
      agentId: "default",
      clientId: m.clientId,
      role: "user",
      text: "hi",
      state: "failed",
      createdAt: new Date().toISOString(),
    };
    s.serverSend({ t: "events", cursor: 1, events: [{ seq: 1, agentId: "default", type: "message.upserted", data: failed }] });
    s.serverSend({ t: "ack", clientId: m.clientId!, messageId: "u-1" });
    await until(async () => (await getOutbox(db)).length === 0, "ack");
    expect(messages.value.get("default")?.map((x) => [x.id, x.state])).toEqual([["u-1", "failed"]]);

    // Retrying a message that is not failed does nothing.
    c.retry({ ...failed, state: "complete" });
    c.retry(failed);
    expect(messages.value.get("default")?.map((x) => [x.id, x.state])).toEqual([["u-1", "sending"]]);
    await until(() => sends(s).length === 2, "resend");
    expect(sends(s)[1]).toEqual({ t: "send", clientId: m.clientId, agentId: "default", text: "hi" });
    expect((await getOutbox(db)).map((o) => o.clientId)).toEqual([m.clientId]);

    s.serverSend({
      t: "events",
      cursor: 2,
      events: [{ seq: 2, agentId: "default", type: "message.upserted", data: { ...failed, state: "complete" } }],
    });
    s.serverSend({ t: "ack", clientId: m.clientId!, messageId: "u-1" });
    await until(async () => (await getOutbox(db)).length === 0, "second ack");
    await tick(10);
    expect(messages.value.get("default")?.map((x) => [x.id, x.state])).toEqual([["u-1", "complete"]]);
    expect((await loadRecent(db, "default")).map((x) => [x.id, x.state])).toEqual([["u-1", "complete"]]);
  });
});

describe("connection rejections", () => {
  it("reports a socket that closes without opening (e.g. 401), not a dropped one", async () => {
    let rejected = 0;
    conn = createConnection({
      url: "ws://test/ws",
      db,
      WebSocket: MockSocket as unknown as typeof WebSocket,
      minDelayMs: 1,
      maxDelayMs: 4,
      onRejected: () => rejected++,
    });
    last().serverDrop(); // refused before the upgrade
    expect(rejected).toBe(1);
    await until(() => MockSocket.instances.length === 2, "retry");
    last().serverOpen();
    last().serverDrop(); // an open socket dropping is just offline
    expect(rejected).toBe(1);
  });

  it("calls onReconnect when a socket opens again, not on the first open; phases follow", async () => {
    let reconnects = 0;
    const c = createConnection({
      url: "ws://test/ws",
      db,
      WebSocket: MockSocket as unknown as typeof WebSocket,
      minDelayMs: 1,
      maxDelayMs: 4,
      onReconnect: () => reconnects++,
    });
    conn = c;
    expect(c.phase).toBe("connecting");
    last().serverOpen();
    expect(c.phase).toBe("open");
    expect(reconnects).toBe(0);
    last().serverDrop();
    expect(c.phase).toBe("backoff");
    await until(() => MockSocket.instances.length === 2, "retry");
    expect(c.phase).toBe("connecting");
    last().serverOpen();
    expect(reconnects).toBe(1);
    c.close();
    expect(c.phase).toBe("closed");
  });
});

describe("prompts and tasks", () => {
  const prompt = (over: Partial<Prompt> = {}): Prompt => ({
    id: "p:1",
    agentId: "default",
    kind: "approval",
    state: "open",
    createdAt: "2026-12-08T10:00:00Z",
    messageId: "a1",
    title: "Hermes wants to delete a folder",
    detail: "rm -rf build",
    cautious: false,
    choices: ["once", "always", "deny"],
    answer: "",
    ...over,
  });
  const task = (over: Partial<Task> = {}): Task => ({
    id: "t:1",
    agentId: "default",
    kind: "subagent",
    state: "running",
    title: "Research",
    summary: "",
    startedAt: "2026-12-08T10:00:00Z",
    canSteer: true,
    canStop: true,
    messageId: "a1",
    ...over,
  });

  async function online() {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    return { c, s };
  }

  it("applies prompt.upserted and persists to IndexedDB", async () => {
    const { s } = await online();
    s.serverSend({
      t: "events",
      cursor: 7,
      events: [
        { seq: 6, agentId: "default", type: "prompt.upserted", data: prompt() },
        { seq: 7, agentId: "default", type: "task.upserted", data: task() },
      ],
    });
    await until(() => prompts("default").value.length === 1, "prompt in store");
    expect(tasks("default").value.map((t) => t.id)).toEqual(["t:1"]);
    expect((await loadPrompts(db, "default")).map((p) => [p.id, p.state])).toEqual([["p:1", "open"]]);
    expect((await loadTasks(db, "default")).map((t) => t.id)).toEqual(["t:1"]);

    s.serverSend({
      t: "events",
      cursor: 8,
      events: [{ seq: 8, agentId: "default", type: "prompt.upserted", data: prompt({ state: "answered", answer: "Allowed once" }) }],
    });
    await until(() => prompts("default").value[0]?.state === "answered", "prompt replaced");
    expect(prompts("default").value).toHaveLength(1);
    expect((await loadPrompts(db, "default")).map((p) => p.state)).toEqual(["answered"]);
    expect(prompts("other").value).toEqual([]);
  });

  it("snapshot replaces prompts", async () => {
    const { s } = await online();
    s.serverSend({
      t: "events",
      cursor: 3,
      events: [
        { seq: 1, agentId: "default", type: "prompt.upserted", data: prompt({ id: "p:gone" }) },
        { seq: 2, agentId: "default", type: "prompt.upserted", data: prompt({ id: "p:done", state: "answered", answer: "Allowed once" }) },
        { seq: 3, agentId: "default", type: "task.upserted", data: task({ id: "t:gone" }) },
      ],
    });
    await until(() => prompts("default").value.length === 2, "prompts in");
    s.serverSend({
      t: "snapshot",
      cursor: 500,
      agents: [],
      messages: [],
      prompts: [prompt({ id: "p:new", createdAt: "2026-12-08T11:00:00Z" })],
      tasks: [task({ id: "t:new" })],
    });
    await until(async () => (await getCursor(db)) === 500, "snapshot applied");
    // Open prompts not in the snapshot are gone; finished ones stay (they can't change).
    await until(() => prompts("default").value.some((p) => p.id === "p:new"), "store replaced");
    expect(prompts("default").value.map((p) => p.id)).toEqual(["p:done", "p:new"]);
    expect((await loadPrompts(db, "default")).map((p) => p.id).sort()).toEqual(["p:done", "p:new"]);
    expect(tasks("default").value.map((t) => t.id)).toEqual(["t:new"]);
  });

  it("answerPrompt sends an answer frame and resolves with the ack's result", async () => {
    const { s } = await online();
    const p = prompt();
    hydratePrompts("default", [p]);
    const r = answerPrompt(conn!, p, { choice: "once" });
    await until(() => s.sent.some((f) => f.t === "answer"), "answer sent");
    const f = s.sent.find((x) => x.t === "answer")!;
    expect(f).toMatchObject({ t: "answer", promptId: "p:1", agentId: "default", choice: "once" });
    s.serverSend({ t: "ack", clientId: (f as { clientId: string }).clientId, messageId: "", result: "resolved" });
    await expect(r).resolves.toBe("resolved");
    // Collapses even if the journaled event is still on its way.
    expect(prompts("default").value[0]).toMatchObject({ state: "answered", answer: "Allowed once" });
  });

  it("answerPrompt rejects with the server's error and keeps the prompt open", async () => {
    const { s } = await online();
    const p = prompt();
    hydratePrompts("default", [p]);
    const r = answerPrompt(conn!, p, { choice: "deny" });
    await until(() => s.sent.some((f) => f.t === "answer"), "answer sent");
    const f = s.sent.find((x) => x.t === "answer") as { clientId: string };
    s.serverSend({ t: "error", clientId: f.clientId, message: "Couldn't send your answer. Try again." });
    expect(await copyOf(r)).toBe("Couldn't send your answer. Try again.");
    expect(prompts("default").value[0].state).toBe("open");
  });

  it("an answer ack with no result is resolved; one with a result not for answers shows as answered elsewhere", async () => {
    const { s } = await online();
    const bare = answerPrompt(conn!, prompt(), { choice: "once" });
    await until(() => s.sent.some((f) => f.t === "answer"), "answer sent");
    const f1 = s.sent.find((x) => x.t === "answer") as { clientId: string };
    s.serverSend({ t: "ack", clientId: f1.clientId, messageId: "" });
    await expect(bare).resolves.toBe("resolved");
    const odd = answerPrompt(conn!, prompt(), { choice: "once" });
    await until(() => s.sent.filter((f) => f.t === "answer").length === 2, "second answer sent");
    const f2 = s.sent.filter((x) => x.t === "answer")[1] as { clientId: string };
    s.serverSend({ t: "ack", clientId: f2.clientId, messageId: "", result: "done" });
    await expect(odd).resolves.toBe("already_resolved");
  });

  it("answers fail at once while offline", async () => {
    start();
    expect(await copyOf(answerPrompt(conn!, prompt(), { choice: "once" }))).toBe("You're offline");
  });

  it("an answer in flight is resent with the same clientId after a reconnect", async () => {
    const { s } = await online();
    const p = prompt();
    const r = answerPrompt(conn!, p, { choice: "once" });
    await until(() => s.sent.some((f) => f.t === "answer"), "answer sent");
    const f = s.sent.find((x) => x.t === "answer") as { clientId: string };
    s.serverDrop();
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.some((x) => x.t === "answer"), "answer resent");
    expect((s2.sent.find((x) => x.t === "answer") as { clientId: string }).clientId).toBe(f.clientId);
    s2.serverSend({ t: "ack", clientId: f.clientId, messageId: "", result: "already_resolved" });
    await expect(r).resolves.toBe("already_resolved");
  });

  it("taskAction sends a task frame and resolves on a bare ack", async () => {
    const { s } = await online();
    const r = taskAction(conn!, task(), "steer", "focus on the tests");
    await until(() => s.sent.some((f) => f.t === "task"), "task sent");
    const f = s.sent.find((x) => x.t === "task") as { clientId: string };
    expect(f).toMatchObject({ t: "task", taskId: "t:1", agentId: "default", action: "steer", text: "focus on the tests" });
    s.serverSend({ t: "ack", clientId: f.clientId, messageId: "" });
    await expect(r).resolves.toBeUndefined();
  });

  it("a request made while the socket opens is sent once", async () => {
    start();
    const s = last();
    s.serverOpen();
    // Before the hello and the flush have gone out.
    const r = taskAction(conn!, task(), "steer", "once only");
    await until(() => s.sent.some((f) => f.t === "hello"), "hello");
    await tick(20);
    expect(s.sent.filter((f) => f.t === "task")).toHaveLength(1);
    const f = s.sent.find((x) => x.t === "task") as { clientId: string };
    s.serverSend({ t: "ack", clientId: f.clientId, messageId: "" });
    await expect(r).resolves.toBeUndefined();
  });

  it("queueAction sends a queueAction frame and does not resend after a reconnect", async () => {
    const { s } = await online();
    const m: Message = { id: "u-1", agentId: "default", role: "user", text: "x", state: "queued", createdAt: "2026-12-08T10:00:00Z" };
    const r = queueAction(conn!, m, "steer");
    await until(() => s.sent.some((f) => f.t === "queueAction"), "frame");
    const f = s.sent.find((x) => x.t === "queueAction") as { clientId: string };
    expect(f).toMatchObject({ t: "queueAction", agentId: "default", messageId: "u-1", action: "steer" });
    s.serverSend({ t: "ack", clientId: f.clientId, messageId: "", result: "done" });
    await expect(r).resolves.toBeUndefined();
  });

  it("queueAction rejects with Hermes's refusal (ack result, then the server's error frame)", async () => {
    const { s } = await online();
    const m: Message = { id: "u-1", agentId: "default", role: "user", text: "x", state: "queued", createdAt: "2026-12-08T10:00:00Z" };
    const cases: [string, string | undefined, string | null][] = [
      ["started", "It already started.", "It already started."],
      ["unavailable", "It can't take that right now.", "It can't take that right now."],
      ["gone", undefined, null],
    ];
    for (const [result, copy, want] of cases) {
      const before = s.sent.length;
      const r = queueAction(conn!, m, "steer");
      const settled = r.then(
        () => null,
        (e: unknown) => errorCopy(e, "fallback"),
      );
      await until(() => s.sent.length > before, "frame");
      const f = s.sent[s.sent.length - 1] as { clientId: string };
      s.serverSend({ t: "ack", clientId: f.clientId, messageId: "", result: result as "started" });
      if (copy) s.serverSend({ t: "error", clientId: f.clientId, message: copy });
      expect(await settled).toBe(want);
    }
  });

  it("a queueAction in flight when the socket drops is not resent", async () => {
    const { s } = await online();
    const m: Message = { id: "u-1", agentId: "default", role: "user", text: "x", state: "queued", createdAt: "2026-12-08T10:00:00Z" };
    const r = queueAction(conn!, m, "cancel");
    await until(() => s.sent.some((f) => f.t === "queueAction"), "frame");
    s.serverDrop();
    expect(await copyOf(r)).toBe("Couldn't send that. Try again.");
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.some((f) => f.t === "hello"), "hello");
    await tick(20);
    expect(s2.sent.filter((f) => f.t === "queueAction")).toHaveLength(0);
  });

  it("a steer in flight when the socket drops is not resent", async () => {
    const { s } = await online();
    const r = taskAction(conn!, task(), "steer", "focus on the tests");
    await until(() => s.sent.some((f) => f.t === "task"), "task sent");
    s.serverDrop();
    // The server doesn't dedupe task actions: resending could steer twice.
    expect(await copyOf(r)).toBe("Couldn't send that. Try again.");
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.some((f) => f.t === "hello"), "hello");
    await tick(20);
    expect(s2.sent.filter((f) => f.t === "task")).toHaveLength(0);
  });
});

describe("connection robustness", () => {
  it("a send the server refuses is marked failed and leaves the outbox (not resent on every reconnect)", async () => {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    const m = c.send("default", "hi");
    await until(() => sends(s).length === 1, "send");
    s.serverSend({ t: "error", clientId: m.clientId, message: "That message couldn't be sent." });
    await until(() => messages.value.get("default")?.[0]?.state === "failed", "failed");
    await until(async () => (await getOutbox(db)).length === 0, "outbox cleared");
    expect((await loadRecent(db, "default")).map((x) => x.state)).toEqual(["failed"]);
    s.serverDrop();
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.some((f) => f.t === "hello"), "hello 2");
    await tick(20);
    expect(sends(s2)).toHaveLength(0);
  });

  it("a message over the size limit fails at once and is never put on the wire", async () => {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    const m = c.send("default", "é".repeat(MAX_SEND_BYTES / 2 + 1));
    expect(m.state).toBe("failed");
    await tick(20);
    expect(sends(s)).toHaveLength(0);
    expect(await getOutbox(db)).toHaveLength(0);
    expect(messages.value.get("default")?.map((x) => x.state)).toEqual(["failed"]);
  });

  it("wake pings an open socket and replaces it when no answer comes", async () => {
    conn = createConnection({
      url: "ws://test/ws",
      db,
      WebSocket: MockSocket as unknown as typeof WebSocket,
      minDelayMs: 1,
      maxDelayMs: 4,
      pongTimeoutMs: 20,
    });
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    // A live socket answers: nothing changes.
    conn.wake();
    expect(s.sent.at(-1)).toEqual({ t: "ping" });
    s.serverSend({ t: "pong" });
    await tick(40);
    expect(MockSocket.instances).toHaveLength(1);
    expect(connection.value).toBe("online");
    // A socket that died silently (a suspended tab): no answer, reconnect.
    conn.wake();
    await until(() => MockSocket.instances.length === 2, "reconnect");
    expect(s.readyState).toBe(MockSocket.CLOSED);
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.some((f) => f.t === "hello"), "hello 2");
  });

  it("tells the server when the page is hidden or visible again, and probes on visible", async () => {
    const doc = Object.assign(new EventTarget(), { visibilityState: "visible" });
    vi.stubGlobal("document", doc);
    try {
      start();
      const s = last();
      s.serverOpen();
      await until(() => s.sent.length === 1, "hello");
      expect(s.wire).toEqual([
        { t: "hello", cursor: 0, features: ["chats"] },
        { t: "visibility", visible: true },
        { t: "view", agentId: "default" },
      ]);
      doc.visibilityState = "hidden";
      doc.dispatchEvent(new Event("visibilitychange"));
      expect(s.wire.at(-1)).toEqual({ t: "visibility", visible: false });
      doc.visibilityState = "visible";
      doc.dispatchEvent(new Event("visibilitychange"));
      expect(s.wire.slice(-2)).toEqual([{ t: "visibility", visible: true }, { t: "ping" }]);
    } finally {
      conn?.close();
      conn = undefined;
      vi.unstubAllGlobals();
    }
  });

  it("a hello sent while hidden says so", async () => {
    vi.stubGlobal("document", Object.assign(new EventTarget(), { visibilityState: "hidden" }));
    try {
      start();
      const s = last();
      s.serverOpen();
      await until(() => s.sent.length === 1, "hello");
      expect(s.wire).toEqual([
        { t: "hello", cursor: 0, features: ["chats"] },
        { t: "visibility", visible: false },
        { t: "view", agentId: "default" },
      ]);
    } finally {
      conn?.close();
      conn = undefined;
      vi.unstubAllGlobals();
    }
  });

  it("works without IndexedDB: connects, sends, applies acks and events in memory", async () => {
    conn = createConnection({
      url: "ws://test/ws",
      db: null,
      WebSocket: MockSocket as unknown as typeof WebSocket,
      minDelayMs: 1,
      maxDelayMs: 4,
    });
    const m = conn.send("default", "hi");
    const s = last();
    s.serverOpen();
    await until(() => sends(s).length === 1, "flush");
    expect(s.sent[0]).toEqual({ t: "hello", cursor: 0, features: ["chats"] });
    s.serverSend({ t: "ack", clientId: m.clientId!, messageId: "u-1" });
    await until(() => messages.value.get("default")?.[0]?.id === "u-1", "acked");
    expect(messages.value.get("default")?.[0]?.state).toBe("complete");
    s.serverSend({
      t: "events",
      cursor: 7,
      events: [
        {
          seq: 7,
          agentId: "default",
          type: "message.upserted",
          data: { id: "a1", agentId: "default", role: "agent", text: "yo", state: "complete", createdAt: new Date().toISOString() },
        },
      ],
    });
    await until(() => messages.value.get("default")?.length === 2, "event applied");
    s.serverDrop();
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.length >= 1, "hello 2");
    expect(s2.sent[0]).toEqual({ t: "hello", cursor: 7, features: ["chats"] });
  });
});

describe("chats", () => {
  for (const withDB of [true, false]) {
    it(`files another chat's events and snapshot under its chat key (${withDB ? "IndexedDB" : "memory"})`, async () => {
      conn = createConnection({ url: "ws://test/ws", db: withDB ? db : null, WebSocket: MockSocket as unknown as typeof WebSocket, minDelayMs: 1, maxDelayMs: 4 });
      const s = last();
      s.serverOpen();
      await until(() => s.sent.length === 1, "hello");
      const at = new Date().toISOString();
      const m = (id: string, sessionId?: string): WireMessage => ({ id, agentId: "default", sessionId, role: "agent", text: id, state: "complete", createdAt: at });
      const agent = { id: "default", name: "default", title: "", avatar: "", status: "Thinking…", unread: 0 };
      s.serverSend({
        t: "events",
        cursor: 3,
        events: [
          { seq: 1, agentId: "default", type: "agent.upserted", data: agent },
          { seq: 2, agentId: "default", type: "message.upserted", data: m("x1", "s2") },
          { seq: 3, agentId: "default", type: "agent.status", data: { status: "Typing…", sessionId: "s2" } },
        ],
      });
      await until(() => status.value.get("default/s2") === "Typing…", "chat status");
      expect(status.value.get("default")).toBe("Thinking…");
      expect(messages.value.get("default/s2")?.map((x) => x.id)).toEqual(["x1"]);
      expect(messages.value.get("default") ?? []).toEqual([]);

      const t: Task = { id: "t1", agentId: "default", sessionId: "s2", kind: "process", state: "running", title: "", summary: "", startedAt: at, canSteer: false, canStop: false, messageId: "" };
      s.serverSend({ t: "snapshot", cursor: 9, agents: [agent], messages: [m("h1"), m("x2", "s2")], prompts: [], tasks: [t] });
      await until(() => messages.value.get("default")?.[0]?.id === "h1", "snapshot");
      await until(() => tasks("default/s2").value.length === 1, "chat task");
      expect(messages.value.get("default/s2")?.map((x) => x.id)).toEqual(["x2"]);
      expect(tasks("default").value).toEqual([]);
      if (withDB) expect((await loadRecent(db, "default/s2")).map((x) => x.id)).toEqual(["x2"]);
    });
  }
});

describe("sessionsChanged and chatClosed", () => {
  it("are passed on to the chats chunk: the menu refetches, a closed visible chat goes home", async () => {
    chatsFrame.value = null;
    start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    s.serverSend({ t: "sessionsChanged", agentId: "default" });
    await until(() => chatsFrame.value !== null, "frame");
    const first = chatsFrame.value;
    expect(first).toEqual({ t: "sessionsChanged", agentId: "default" });
    // Each frame is a new value, so the same agent twice still refetches twice.
    s.serverSend({ t: "sessionsChanged", agentId: "default" });
    await until(() => chatsFrame.value !== first, "second frame");
    s.serverSend({ t: "chatClosed", agentId: "default", sessionId: "s2", reason: "limit" });
    await until(() => chatsFrame.value?.t === "chatClosed", "chatClosed");
    expect(chatsFrame.value).toEqual({ t: "chatClosed", agentId: "default", sessionId: "s2", reason: "limit" });
  });
});

describe("chats", () => {
  const views = (s: MockSocket) => s.wire.filter((f) => f.t === "view");

  it("the hello says the client speaks chats, and the chat shown follows it", async () => {
    currentAgent.value = "a";
    visibleChat.value = new Map([["a", "s2"]]);
    start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    expect(s.wire.map((f) => f.t)).toEqual(["hello", "visibility", "view"]);
    expect(s.wire[0]).toEqual({ t: "hello", cursor: 0, features: ["chats"] });
    expect(views(s)).toEqual([{ t: "view", agentId: "a", sessionId: "s2" }]);
  });

  it("sends view on every switch, of chat or of agent, once helloed", async () => {
    currentAgent.value = "a";
    start();
    const s = last();
    // Not before the hello.
    visibleChat.value = new Map([["a", "s1"]]);
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    expect(views(s)).toEqual([{ t: "view", agentId: "a", sessionId: "s1" }]);
    visibleChat.value = new Map([["a", "s2"]]);
    currentAgent.value = "b";
    visibleChat.value = new Map([["a", "s2"], ["b", "s9"]]);
    visibleChat.value = new Map([["b", "s9"]]);
    currentAgent.value = "a";
    expect(views(s).slice(1)).toEqual([
      { t: "view", agentId: "a", sessionId: "s2" },
      { t: "view", agentId: "b" },
      { t: "view", agentId: "b", sessionId: "s9" },
      { t: "view", agentId: "a" },
    ]);
    // A reconnect says it again.
    s.serverDrop();
    await until(() => MockSocket.instances.length === 2, "reconnect");
    const s2 = last();
    s2.serverOpen();
    await until(() => s2.sent.length === 1, "hello 2");
    expect(views(s2)).toEqual([{ t: "view", agentId: "a" }]);
  });

  it("a send in another chat carries its sessionId, and its bubble shows only there", async () => {
    const c = start();
    const m = c.send("a/s2", "hi there");
    expect(m).toMatchObject({ agentId: "a", sessionId: "s2", text: "hi there" });
    expect(messages.value.get("a/s2")?.map((x) => x.text)).toEqual(["hi there"]);
    expect(messages.value.get("a")).toBeUndefined();
    await until(async () => (await getOutbox(db)).length === 1, "outbox");
    expect((await getOutbox(db))[0]).toMatchObject({ agentId: "a", sessionId: "s2" });
    expect((await loadRecent(db, "a/s2")).map((x) => x.text)).toEqual(["hi there"]);
    const s = last();
    s.serverOpen();
    await until(() => sends(s).length === 1, "flush");
    expect(sends(s)[0]).toEqual({ t: "send", clientId: m.clientId, agentId: "a", sessionId: "s2", text: "hi there" });
    // A send made while that chat is busy waits (its own status, not the Bot Chat's).
    setStatus("a/s2", "Typing…");
    expect(c.send("a/s2", "more").state).toBe("queued");
    expect(c.send("a", "home").state).toBe("sending");
  });

  it("a send in another chat without IndexedDB carries its sessionId too", async () => {
    conn = createConnection({ url: "ws://test/ws", db: null, WebSocket: MockSocket as unknown as typeof WebSocket, minDelayMs: 1, maxDelayMs: 4 });
    const m = conn.send("a/s2", "hi");
    const s = last();
    s.serverOpen();
    await until(() => sends(s).length === 1, "flush");
    expect(sends(s)[0]).toEqual({ t: "send", clientId: m.clientId, agentId: "a", sessionId: "s2", text: "hi" });
  });
});

describe("IndexedDB and memory agree", () => {
  /**
   * One session: sends while offline, events (the server copy of a send, an
   * agent reply), acks with and without the server copy, a refused send, a
   * retry, and a snapshot with a send still waiting. Returns the in-memory
   * chat and, with IndexedDB, what a reload would paint.
   */
  async function session(withDB: boolean) {
    resetChat();
    MockSocket.instances = [];
    let ids = 0;
    vi.spyOn(globalThis.crypto, "randomUUID").mockImplementation(() => `00000000-0000-4000-8000-${String(++ids).padStart(12, "0")}`);
    vi.useFakeTimers({ toFake: ["Date"] });
    let clock = Date.parse("2026-12-08T10:00:00Z");
    const step = () => vi.setSystemTime((clock += 1000));
    const at = () => new Date(clock).toISOString();
    try {
      step();
      const c = createConnection({ url: "ws://test/ws", db: withDB ? db : null, WebSocket: MockSocket as unknown as typeof WebSocket, minDelayMs: 1, maxDelayMs: 4 });
      conn = c;
      const m1 = c.send("default", "one");
      step();
      const m2 = c.send("default", "two");
      const s = last();
      s.serverOpen();
      await until(() => sends(s).length === 2, "flush");
      step();
      const user = (m: Message, id: string, state: WireMessage["state"]): WireMessage => ({
        id,
        agentId: "default",
        clientId: m.clientId,
        role: "user",
        text: m.text,
        state,
        createdAt: m.createdAt,
      });
      const reply: WireMessage = { id: "a1", agentId: "default", role: "agent", text: "", state: "streaming", createdAt: at() };
      s.serverSend({
        t: "events",
        cursor: 3,
        events: [
          { seq: 1, agentId: "default", type: "agent.upserted", data: { id: "default", name: "Hermes", title: "", avatar: "", status: "", unread: 0 } },
          { seq: 2, agentId: "default", type: "message.upserted", data: user(m1, "u1", "complete") },
          { seq: 3, agentId: "default", type: "message.upserted", data: reply },
        ],
      });
      s.serverSend({ t: "ack", clientId: m1.clientId!, messageId: "u1" });
      // No server copy before this ack: the optimistic copy moves to the server id.
      s.serverSend({ t: "ack", clientId: m2.clientId!, messageId: "u2" });
      s.serverSend({ t: "events", cursor: 4, events: [{ seq: 4, agentId: "default", type: "message.upserted", data: { ...reply, text: "done", state: "complete" } }] });
      await until(() => messages.value.get("default")?.some((m) => m.id === "u2") ?? false, "acks");
      step();
      const m3 = c.send("default", "refused");
      await until(() => sends(s).length === 3, "send 3");
      s.serverSend({ t: "error", clientId: m3.clientId, message: "That message couldn't be sent." });
      await until(() => messages.value.get("default")?.some((m) => m.state === "failed") ?? false, "failed");
      c.retry(messages.value.get("default")!.find((m) => m.state === "failed")!);
      await until(() => sends(s).length === 4, "retry");
      s.serverSend({ t: "events", cursor: 5, events: [{ seq: 5, agentId: "default", type: "message.upserted", data: user(m3, "u3", "failed") }] });
      s.serverSend({ t: "ack", clientId: m3.clientId!, messageId: "u3" });
      await until(() => messages.value.get("default")?.some((m) => m.id === "u3") ?? false, "retry acked");
      // A send the server journals queued (the agent turned busy) stays waiting after its ack.
      step();
      const m4 = c.send("default", "busy");
      await until(() => sends(s).length === 5, "send 4");
      s.serverSend({ t: "events", cursor: 6, events: [{ seq: 6, agentId: "default", type: "message.upserted", data: user(m4, "u4", "queued") }] });
      s.serverSend({ t: "ack", clientId: m4.clientId!, messageId: "u4" });
      // A send to no agent: journaled failed, acked, then refused.
      step();
      const m5 = c.send("nobody", "lost");
      await until(() => sends(s).length === 6, "send 5");
      s.serverSend({ t: "events", cursor: 7, events: [{ seq: 7, agentId: "nobody", type: "message.upserted", data: { ...user(m5, "u5", "failed"), agentId: "nobody" } }] });
      s.serverSend({ t: "ack", clientId: m5.clientId!, messageId: "u5" });
      s.serverSend({ t: "error", clientId: m5.clientId, message: "No agent to send to." });
      await until(() => messages.value.get("nobody")?.[0]?.id === "u5", "no-agent ack");
      await tick(10);
      const beforeSnapshot = {
        busy: messages.value.get("default")?.find((m) => m.id === "u4"),
        upNext: upNext("default").value.map((m) => m.id),
        nobody: messages.value.get("nobody"),
      };
      step();
      s.serverDrop();
      step();
      c.send("default", "waiting");
      await until(() => MockSocket.instances.length === 2, "reconnect");
      const s2 = last();
      s2.serverOpen();
      await until(() => sends(s2).length === 1, "flush 2");
      s2.serverSend({
        t: "snapshot",
        cursor: 900,
        agents: [{ id: "default", name: "Hermes", title: "", avatar: "", status: "Thinking…", unread: 0 }],
        messages: [user(m1, "u1", "complete"), user(m2, "u2", "complete"), { ...reply, text: "done", state: "complete" }, user(m3, "u3", "complete")],
        prompts: [],
        tasks: [],
      });
      await until(() => messages.value.get("default")?.length === 5, "snapshot");
      await tick(10);
      const memory = messages.value.get("default");
      const cached = withDB ? await loadRecent(db, "default") : undefined;
      c.close();
      conn = undefined;
      return { memory, cached, status: status.value.get("default"), beforeSnapshot };
    } finally {
      vi.useRealTimers();
      vi.restoreAllMocks();
    }
  }

  it("the same session through IndexedDB and through memory yields the same messages", async () => {
    const viaDB = await session(true);
    const inMemory = await session(false);
    expect(viaDB.memory?.map((m) => [m.text, m.state])).toEqual([
      ["one", "complete"],
      ["two", "complete"],
      ["done", "complete"],
      ["refused", "complete"],
      ["waiting", "sending"],
    ]);
    expect(viaDB.beforeSnapshot.busy?.state).toBe("queued");
    expect(viaDB.beforeSnapshot.upNext).toEqual(["u4"]);
    expect(viaDB.beforeSnapshot.nobody?.map((m) => [m.id, m.state])).toEqual([["u5", "failed"]]);
    expect(inMemory.beforeSnapshot).toEqual(viaDB.beforeSnapshot);
    expect(inMemory.memory).toEqual(viaDB.memory);
    expect(viaDB.cached).toEqual(viaDB.memory);
    expect(inMemory.status).toBe(viaDB.status);
  });
});
