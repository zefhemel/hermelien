// A lazy chunk (cards, the menu, the server update, the login form): its
// module, null until loaded, and a load() that fetches it once. Through
// importWithRecovery, so a chunk missing after a deploy reloads onto the new
// build. A failed load is tried again on the next call. load() never rejects.

import { signal, type Signal } from "@preact/signals";
import { importWithRecovery } from "./update";

export function lazy<T>(load: () => Promise<T>): [Signal<T | null>, () => Promise<void>] {
  const mod = signal<T | null>(null);
  let loading: Promise<void> | null = null;
  return [
    mod,
    () =>
      (loading ??= importWithRecovery(load).then(
        (m) => void (mod.value = m),
        () => void (loading = null),
      )),
  ];
}
