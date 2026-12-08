// An init script for the push e2e tests: Notification and PushManager answer
// as a browser that can be asked would, without a real push service or a
// permission prompt. Notification.requestPermission counts its calls in
// window.__pushStub.requests and grants; PushManager subscribes to the given
// subscription (the fake push service's, see fakepush.ts).

import type { Page } from "@playwright/test";
import type { PushKeys } from "./fakepush";

export interface PushStubState {
  /** Calls to Notification.requestPermission. */
  requests: number;
  /** The current permission (mutable). */
  permission: NotificationPermission;
  /** Calls to PushManager.prototype.subscribe. */
  subscribes: number;
}

export async function stubPush(page: Page, sub: PushKeys, opts: { permission?: NotificationPermission } = {}): Promise<void> {
  await page.addInitScript(
    ({ sub, permission }) => {
      const state = { requests: 0, permission, subscribes: 0 };
      (window as unknown as { __pushStub: typeof state }).__pushStub = state;
      Object.defineProperty(Notification, "permission", { configurable: true, get: () => state.permission });
      Object.defineProperty(Notification, "requestPermission", {
        configurable: true,
        value: () => {
          state.requests++;
          state.permission = "granted";
          return Promise.resolve("granted");
        },
      });
      let current: object | null = null;
      const make = () => {
        const s = {
          endpoint: sub.endpoint,
          expirationTime: null,
          options: { userVisibleOnly: true, applicationServerKey: null },
          getKey: () => null,
          toJSON: () => ({ endpoint: sub.endpoint, expirationTime: null, keys: { ...sub.keys } }),
          unsubscribe: () => {
            current = null;
            return Promise.resolve(true);
          },
        };
        return s;
      };
      PushManager.prototype.subscribe = function () {
        state.subscribes++;
        current ??= make();
        return Promise.resolve(current as PushSubscription);
      };
      PushManager.prototype.getSubscription = function () {
        return Promise.resolve(current as PushSubscription | null);
      };
    },
    { sub, permission: opts.permission ?? "default" },
  );
}
