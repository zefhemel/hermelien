// Cards (prompts, tasks), their sheets and the up next tray load as their own
// chunk (cards.ts), with their CSS, so they stay out of the first-screen
// budget: preloaded once the app is idle, or as soon as a card is in the chat
// or a message waits. Until then a card shows its title only.

import { signal, type Signal } from "@preact/signals";
import { importWithRecovery } from "../update";

type CardModule = typeof import("./cards");

export const cardModule: Signal<CardModule | null> = signal(null);

let loading: Promise<void> | null = null;

export function loadCards(): Promise<void> {
  loading ??= importWithRecovery(() => import("./cards")).then(
    (m) => {
      cardModule.value = m;
    },
    (err: unknown) => {
      loading = null;
      throw err;
    },
  );
  return loading;
}
