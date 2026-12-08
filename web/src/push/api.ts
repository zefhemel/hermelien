// The push API (internal/server/pushapi.go): the server's public key, and
// storing or forgetting this device's subscription.

import { apiFetch } from "../api";

const SUBSCRIPTION = "/api/push/subscription";
const json = { "Content-Type": "application/json" };

/** The server's VAPID public key (base64url); rejects when push is off (404). */
export async function getPushKey(): Promise<string> {
  const { publicKey } = await apiFetch<{ publicKey: string }>("/api/push", {
    headers: { Accept: "application/json" },
    fallback: "Notifications are off",
  });
  return publicKey;
}

/** Stores this device's subscription (PushSubscription.toJSON()). */
export async function putSubscription(sub: unknown): Promise<void> {
  await apiFetch<unknown>(SUBSCRIPTION, { method: "PUT", headers: json, body: JSON.stringify(sub), fallback: "Couldn't turn on notifications" });
}

/** Forgets the subscription with this endpoint. */
export async function deleteSubscription(endpoint: string): Promise<void> {
  await apiFetch<unknown>(SUBSCRIPTION, {
    method: "DELETE",
    headers: json,
    body: JSON.stringify({ endpoint }),
    fallback: "Couldn't turn off notifications",
  });
}
