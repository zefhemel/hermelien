// This device's push subscription: whether push can work here, turning it on
// (from a click) and off, keeping the server's copy current, and clearing
// shown notifications once the app is in front.

import { signal } from "@preact/signals";
import { deleteSubscription, getPushKey, putSubscription } from "./api";
import { keyBytes } from "./sw";

export type PushSupport = "unsupported" | "needs-install" | "default" | "granted" | "denied";

/** What pushSupport reads (the window by default; tests pass their own). */
export interface PushEnv {
  navigator: { userAgent: string; platform?: string; maxTouchPoints?: number; standalone?: boolean; serviceWorker?: unknown };
  Notification?: { permission: NotificationPermission };
  PushManager?: unknown;
  matchMedia?: (query: string) => { matches: boolean };
}

/** Set when push was turned off on this device; resyncPush then leaves it off. */
export const PUSH_OFF_KEY = "hermelien:push-off";

/**
 * Whether push can work here: iOS/iPadOS only offers it to the Home Screen
 * app ("needs-install" in Safari), else the browser's permission.
 */
export function pushSupport(env: PushEnv = globalThis as unknown as PushEnv): PushSupport {
  const nav = env.navigator;
  if (!nav) return "unsupported";
  const ios = /iPhone|iPad/.test(nav.userAgent) || (nav.platform === "MacIntel" && (nav.maxTouchPoints ?? 0) > 1);
  const standalone = nav.standalone === true || env.matchMedia?.("(display-mode: standalone)").matches === true;
  if (ios && !standalone) return "needs-install";
  if (!env.Notification || !env.PushManager || !nav.serviceWorker) return "unsupported";
  return env.Notification.permission;
}

/** This device's push support, for the UI; refreshed after enablePush/disablePush. */
export const pushState = signal<PushSupport>(pushSupport());

/** Whether push was turned off on this device. */
export function isPushOff(): boolean {
  try {
    return localStorage.getItem(PUSH_OFF_KEY) !== null;
  } catch {
    return false;
  }
}

function setOff(off: boolean): void {
  try {
    if (off) localStorage.setItem(PUSH_OFF_KEY, "1");
    else localStorage.removeItem(PUSH_OFF_KEY);
  } catch {
    // Storage blocked: the setting lasts until reload.
  }
}

/**
 * reg's subscription, made with the server's current key: a missing one, or
 * one made with another key (the server's key was regenerated), is replaced.
 */
async function subscribe(reg: ServiceWorkerRegistration): Promise<PushSubscription> {
  const key = keyBytes(await getPushKey());
  const sub = await reg.pushManager.getSubscription();
  if (sub && String(new Uint8Array(sub.options.applicationServerKey ?? [])) === String(key)) return sub;
  await sub?.unsubscribe();
  return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key as BufferSource });
}

/**
 * Asks for permission and, when given, subscribes and stores the
 * subscription. Call it from a click, before anything else is awaited.
 */
export async function enablePush(): Promise<PushSupport> {
  try {
    if ((await Notification.requestPermission()) === "granted") {
      const sub = await subscribe(await navigator.serviceWorker.ready);
      await putSubscription(sub.toJSON());
      setOff(false);
    }
  } finally {
    pushState.value = pushSupport();
  }
  return pushState.value;
}

/** Unsubscribes, forgets the subscription on the server and remembers "off". */
export async function disablePush(): Promise<void> {
  setOff(true);
  try {
    const sub = await (await navigator.serviceWorker.getRegistration())?.pushManager.getSubscription();
    if (sub) {
      const { endpoint } = sub;
      await sub.unsubscribe();
      await deleteSubscription(endpoint);
    }
  } finally {
    pushState.value = pushSupport();
  }
}

/**
 * At launch: when push is allowed and not turned off here, stores the current
 * subscription again (the server may have lost it, or this device's cookie),
 * subscribing again without asking if it vanished or was made with a key the
 * server no longer has. Errors are swallowed.
 */
export async function resyncPush(): Promise<void> {
  try {
    if (pushSupport() !== "granted" || isPushOff()) return;
    const reg = await navigator.serviceWorker.getRegistration();
    if (!reg) return;
    await putSubscription((await subscribe(reg)).toJSON());
  } catch {
    // Offline, or push off on the server: the next launch tries again.
  }
}

/** Closes every notification this app has shown. */
export async function clearShownNotifications(): Promise<void> {
  try {
    const reg = await navigator.serviceWorker?.getRegistration();
    for (const n of (await reg?.getNotifications()) ?? []) n.close();
  } catch {
    // No service worker here.
  }
}
