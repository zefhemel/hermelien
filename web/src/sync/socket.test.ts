import { afterEach, describe, expect, it, vi } from "vitest";
import type { ClientFrame } from "../protocol";
import { SyncSocket, type SocketHandlers } from "./socket";

class MockSocket {
  static last: MockSocket;
  readyState = 0;
  /** Frames sent, visibility frames left out (see wire). */
  sent: ClientFrame[] = [];
  /** Every frame sent, in order. */
  wire: ClientFrame[] = [];
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  url: string;
  constructor(url: string) {
    this.url = url;
    MockSocket.last = this;
  }
  send(data: string) {
    if (this.readyState !== 1) throw new Error("not open");
    const f = JSON.parse(data) as ClientFrame;
    this.wire.push(f);
    if (f.t !== "visibility") this.sent.push(f);
  }
  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
  serverOpen() {
    this.readyState = 1;
    this.onopen?.();
  }
}

function open(on: Partial<SocketHandlers> = {}) {
  const handlers: SocketHandlers = { onOpen() {}, onMessage() {}, onClose() {}, onSilent() {}, ...on };
  const s = new SyncSocket(MockSocket as unknown as typeof WebSocket, "ws://test/ws", handlers);
  const ws = MockSocket.last;
  return { s, ws };
}

const send = { t: "send", clientId: "c1", agentId: "default", text: "hi" } as const;

afterEach(() => {
  vi.useRealTimers();
});

describe("SyncSocket", () => {
  it("the hello is followed by the page's visibility", () => {
    const { s, ws } = open();
    ws.serverOpen();
    s.hello(5, [], true);
    expect(ws.wire).toEqual([
      { t: "hello", cursor: 5, features: ["chats"] },
      { t: "visibility", visible: true },
    ]);
  });

  it("visibility goes out only after the hello", () => {
    const { s, ws } = open();
    ws.serverOpen();
    s.visibility(false);
    expect(ws.wire).toEqual([]);
    s.hello(0, [], true);
    s.visibility(false);
    expect(ws.wire.at(-1)).toEqual({ t: "visibility", visible: false });
    expect(ws.wire).toHaveLength(3);
  });

  it("a frame sent before hello goes out once after hello, and never twice", () => {
    const { s, ws } = open();
    ws.serverOpen();
    s.sendOnce(send);
    expect(ws.sent).toEqual([]);
    s.hello(7, [send], true);
    s.sendOnce(send);
    expect(ws.sent).toEqual([{ t: "hello", cursor: 7, features: ["chats"] }, send]);
  });

  it("a request already sent on the socket is not flushed again after hello", () => {
    const { s, ws } = open();
    ws.serverOpen();
    const answer = { t: "answer", clientId: "a1", promptId: "p", agentId: "default", choice: "once" } as const;
    expect(s.trySend(answer)).toBe(true);
    s.hello(0, [answer], true);
    expect(ws.sent).toEqual([answer, { t: "hello", cursor: 0, features: ["chats"] }]);
  });

  it("resend puts a frame on the wire again", () => {
    const { s, ws } = open();
    ws.serverOpen();
    s.hello(0, [send], true);
    s.resend(send);
    expect(ws.sent).toEqual([{ t: "hello", cursor: 0, features: ["chats"] }, send, send]);
  });

  it("trySend fails before open and after close", () => {
    const { s, ws } = open();
    expect(s.trySend({ t: "ping" })).toBe(false);
    ws.serverOpen();
    expect(s.trySend({ t: "ping" })).toBe(true);
    s.close();
    expect(s.trySend({ t: "ping" })).toBe(false);
    expect(ws.readyState).toBe(3);
  });

  it("events from a disposed socket do not reach its handlers", () => {
    const seen: string[] = [];
    const { s, ws } = open({
      onOpen: () => seen.push("open"),
      onMessage: (d) => seen.push(d),
      onClose: () => seen.push("close"),
    });
    s.close();
    ws.onopen?.();
    ws.onmessage?.({ data: "x" });
    ws.onclose?.();
    expect(seen).toEqual([]);
  });

  it("reports a close by the other side once, with whether it had opened", () => {
    const closes: boolean[] = [];
    const a = open({ onClose: (o) => closes.push(o) });
    a.ws.close();
    a.ws.onclose?.();
    const b = open({ onClose: (o) => closes.push(o) });
    b.ws.serverOpen();
    b.ws.close();
    expect(closes).toEqual([false, true]);
  });

  it("a ping unanswered in time reports the socket silent; anything heard cancels it", () => {
    vi.useFakeTimers();
    let silent = 0;
    const { s, ws } = open({ onSilent: () => silent++ });
    ws.serverOpen();
    expect(s.ping(100)).toBe(true);
    expect(s.ping(100)).toBe(true); // one ping at a time
    expect(ws.sent).toEqual([{ t: "ping" }]);
    ws.onmessage?.({ data: '{"t":"pong"}' });
    vi.advanceTimersByTime(200);
    expect(silent).toBe(0);
    s.ping(100);
    vi.advanceTimersByTime(100);
    expect(silent).toBe(1);
  });

  it("a closed socket's pending ping never fires", () => {
    vi.useFakeTimers();
    let silent = 0;
    const { s, ws } = open({ onSilent: () => silent++ });
    ws.serverOpen();
    s.ping(100);
    s.close();
    vi.advanceTimersByTime(200);
    expect(silent).toBe(0);
  });
});
