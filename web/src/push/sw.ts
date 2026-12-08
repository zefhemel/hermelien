// Push handlers for the service worker (src/sw.ts registers them).
//
// The server sends one Declarative Web Push payload to every browser
// ({"web_push": 8030, "notification": {...}}). Where this worker runs it shows
// the notification itself, so a click lands in onNotificationClick and can
// reuse an open window. Types are structural so this module also compiles
// (and is tested) under the DOM config.

export interface PushNotice {
  title: string;
  options: { body?: string; tag?: string; renotify?: boolean; data: { url: string; agentId?: string } };
}

export interface WindowLike {
  url: string;
  focused?: boolean;
  visibilityState?: string;
  focus(): Promise<unknown>;
  postMessage(m: unknown): void;
}

export interface SwLike {
  location: { origin: string };
  registration: {
    showNotification(title: string, o: object): Promise<void>;
    pushManager: { subscribe(o: object): Promise<{ toJSON(): unknown }> };
  };
  clients: {
    matchAll(o: { type: "window"; includeUncontrolled: boolean }): Promise<readonly WindowLike[]>;
    openWindow(url: string): Promise<unknown>;
  };
}

// Browsers require a visible notification for every push, so a payload that
// can't be read still shows this.
const GENERIC: PushNotice = { title: "Hermelien", options: { body: "Something new", data: { url: "/" } } };

function record(v: unknown): Record<string, unknown> | null {
  return typeof v === "object" && v !== null ? (v as Record<string, unknown>) : null;
}

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

/** A same-origin path and query ("/…") for raw, else "/". */
export function safeUrl(raw: unknown, origin: string): string {
  if (typeof raw !== "string") return "/";
  let u: URL;
  try {
    u = new URL(raw, origin);
  } catch {
    return "/";
  }
  return u.origin === origin ? u.pathname + u.search : "/";
}

/** The notification to show for a push payload (generic when malformed). */
export function noticeFrom(json: unknown, origin: string): PushNotice {
  const n = record(record(json)?.notification);
  const title = str(n?.title);
  if (!n || !title) return GENERIC;
  const data = record(n.data);
  const options: PushNotice["options"] = { data: { url: safeUrl(data?.url ?? n.navigate, origin) } };
  const body = str(n.body);
  if (body) options.body = body;
  const tag = str(n.tag);
  if (tag) {
    options.tag = tag;
    if (n.renotify === true) options.renotify = true;
  }
  const agentId = str(data?.agentId);
  if (agentId) options.data.agentId = agentId;
  return { title, options };
}

export function onPush(data: { json(): unknown } | null, sw: SwLike): Promise<void> {
  let json: unknown = null;
  try {
    json = data?.json() ?? null;
  } catch {
    // Not JSON: show the generic notification.
  }
  const { title, options } = noticeFrom(json, sw.location.origin);
  return sw.registration.showNotification(title, options);
}

export async function onNotificationClick(n: { data?: unknown; close(): void }, sw: SwLike): Promise<void> {
  n.close();
  const origin = sw.location.origin;
  const url = safeUrl(record(n.data)?.url, origin);
  const all = await sw.clients.matchAll({ type: "window", includeUncontrolled: true });
  const mine = all.filter((c) => {
    try {
      return new URL(c.url).origin === origin;
    } catch {
      return false;
    }
  });
  const win = mine.find((c) => c.focused) ?? mine.find((c) => c.visibilityState === "visible") ?? mine[0];
  if (!win) {
    await sw.clients.openWindow(url);
    return;
  }
  try {
    await win.focus();
  } catch {
    // Focus may be refused; the page still opens the link.
  }
  win.postMessage({ type: "OPEN_LINK", url });
}

// base64url (padding optional) → bytes, for applicationServerKey: every
// browser takes a BufferSource, not every one a string.
export function keyBytes(b64url: string): Uint8Array {
  const b64 = b64url.replace(/-/g, "+").replace(/_/g, "/");
  const bin = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

/** Subscribes again with the server's key and stores the new subscription. */
export async function onSubscriptionChange(sw: SwLike, fetchFn: typeof fetch): Promise<void> {
  try {
    const res = await fetchFn("/api/push");
    if (!res.ok) return;
    const key = str(record(await res.json())?.publicKey);
    if (!key) return;
    const sub = await sw.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(key) });
    await fetchFn("/api/push/subscription", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(sub.toJSON()),
    });
  } catch {
    // Offline, or push turned off on the server: nothing to store.
  }
}
