// One sync WebSocket and what belongs to it alone: whether its hello went
// out, the frames already sent on it, and its ping/pong liveness probe.
//
// Once closed (by its owner or by the other side) a SyncSocket is disposed:
// late events from the WebSocket are dropped, its probe stops, and nothing
// more is sent on it. The connection makes a new one for every attempt.

import type { ClientFrame, ViewFrame } from "../protocol";

const OPEN = 1;

export interface SocketHandlers {
  onOpen(): void;
  /** Any message (anything heard means the socket is alive). */
  onMessage(data: string): void;
  /** Closed by the other side or the network, not by close(); `opened` says whether it ever opened. */
  onClose(opened: boolean): void;
  /** A ping went unanswered in time: the socket is dead. */
  onSilent(): void;
}

/** Frames the server handles once per clientId; a socket sends each at most once. */
export type TrackedFrame = Extract<ClientFrame, { clientId: string }>;

/** What goes out once helloed: a tracked frame, or the chat shown (which has no clientId). */
type AfterHello = TrackedFrame | ViewFrame;

export class SyncSocket {
  private readonly ws: WebSocket;
  private disposed = false;
  private opened = false;
  /** Sends wait for the hello (the flush after it sends them otherwise). */
  private helloed = false;
  /** clientIds already sent on this socket. */
  private readonly sent = new Set<string>();
  /** Set while a ping waits for its pong. */
  private pongTimer: ReturnType<typeof setTimeout> | undefined;
  private readonly on: SocketHandlers;

  /** Throws if the WebSocket constructor does. */
  constructor(WS: typeof WebSocket, url: string, on: SocketHandlers) {
    this.on = on;
    const ws = new WS(url);
    this.ws = ws;
    ws.onopen = () => {
      if (this.disposed) return;
      this.opened = true;
      on.onOpen();
    };
    ws.onmessage = (ev: MessageEvent) => {
      if (this.disposed) return;
      clearTimeout(this.pongTimer);
      this.pongTimer = undefined;
      on.onMessage(String(ev.data));
    };
    // An error is followed by a close.
    ws.onclose = () => {
      if (this.disposed) return;
      this.dispose();
      on.onClose(this.opened);
    };
  }

  get open(): boolean {
    return !this.disposed && this.ws.readyState === OPEN;
  }

  /** Puts a frame on the wire; false if it could not be sent. */
  trySend(f: ClientFrame): boolean {
    if (!this.open) return false;
    try {
      this.ws.send(JSON.stringify(f));
    } catch {
      return false;
    }
    if ("clientId" in f) this.sent.add(f.clientId);
    return true;
  }

  /**
   * Sends the hello (this client speaks chats: the server sends it every
   * chat's entities), the page's visibility, then the frames waiting for it
   * that are not on the wire yet.
   */
  hello(cursor: number, waiting: Iterable<AfterHello>, visible: boolean): void {
    this.trySend({ t: "hello", cursor, features: ["chats"] });
    this.helloed = true;
    this.visibility(visible);
    for (const f of waiting) this.sendOnce(f);
  }

  /** Tells the server whether the page is visible (once helloed: the hello sends it first). */
  visibility(visible: boolean): void {
    if (this.helloed) this.trySend({ t: "visibility", visible });
  }

  /** Sends a frame after the hello, unless it already went out on this socket (a view always goes). */
  sendOnce(f: AfterHello): void {
    if (this.helloed && !this.sent.has((f as TrackedFrame).clientId)) this.trySend(f);
  }

  /** Sends a frame again, even if it already went out on this socket. */
  resend(f: TrackedFrame): void {
    this.sent.delete(f.clientId);
    this.sendOnce(f);
  }

  /**
   * Pings an open socket; onSilent fires if nothing is heard within
   * `timeoutMs`. One ping at a time. False if the ping could not be sent.
   */
  ping(timeoutMs: number): boolean {
    if (!this.open || this.pongTimer !== undefined) return true;
    if (!this.trySend({ t: "ping" })) return false;
    this.pongTimer = setTimeout(() => {
      this.pongTimer = undefined;
      if (!this.disposed) this.on.onSilent();
    }, timeoutMs);
    return true;
  }

  /** Closes and disposes the socket; its handlers are not called again. */
  close(): void {
    if (this.disposed) return;
    this.dispose();
    try {
      this.ws.close();
    } catch {
      // ignore
    }
  }

  private dispose(): void {
    this.disposed = true;
    clearTimeout(this.pongTimer);
  }
}
