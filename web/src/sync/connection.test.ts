import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { ClientFrame, Message, ServerFrame } from "../protocol";
import { getCursor, getOutbox, loadRecent, openDB, type DB } from "../store/db";
import { agents, connection, messages, resetChat, status } from "../store/chat";
import { connect, type Connection } from "./connection";

class MockSocket {
  static instances: MockSocket[] = [];
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  readyState = MockSocket.CONNECTING;
  sent: ClientFrame[] = [];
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
    this.sent.push(JSON.parse(data) as ClientFrame);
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
  conn = connect({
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
    expect(s.sent[0]).toEqual({ t: "hello", cursor: 0 });
    expect(sends(s).map((f) => f.t === "send" && f.text)).toEqual(["first", "second"]);
    expect(connection.value).toBe("online");

    await tick(10);
    expect(sends(s)).toHaveLength(2); // flushed exactly once

    s.serverSend({ t: "ack", clientId: m1.clientId!, messageId: "u1" });
    await until(async () => (await getOutbox(db)).length === 1, "ack deletes outbox row");
    expect((await getOutbox(db))[0].clientId).toBe(m2.clientId);
  });

  it("duplicate ack does not duplicate message", async () => {
    const c = start();
    const s = last();
    s.serverOpen();
    await until(() => s.sent.length === 1, "hello");
    const m = c.send("default", "hi");
    await until(() => sends(s).length === 1, "send");

    const ack: ServerFrame = { t: "ack", clientId: m.clientId!, messageId: "u-1" };
    const server: Message = {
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
    expect(s1.sent[0]).toEqual({ t: "hello", cursor: 0 });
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
    expect(s2.sent[0]).toEqual({ t: "hello", cursor: 42 });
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

    const failed: Message = {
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
    conn = connect({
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
});
