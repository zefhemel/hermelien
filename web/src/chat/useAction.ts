// A button's request to the server: which ones are in flight and why the last
// one failed, in the copy the user sees (copy.ts). Safe to settle after the
// component has gone: nothing is set then.

import { useEffect, useRef, useState } from "preact/hooks";
import { errorCopy } from "./copy";

export interface Action {
  /** The key of the newest action still in flight, if any. */
  pending: string | null;
  /** Whether an action under key is in flight, whatever started after it. */
  isPending(key: string): boolean;
  /** Why the last action failed, until the next one starts. */
  error: string | null;
  /** Runs fn under key; a failure shows errorCopy(e, fallback). Never rejects. */
  run(key: string, fn: () => Promise<unknown>, fallback: string): Promise<void>;
}

export function useAction(): Action {
  // In start order; each run has its own entry, so settling one leaves the rest.
  const [flying, setFlying] = useState<readonly { key: string }[]>([]);
  const [error, setError] = useState<string | null>(null);
  const mounted = useRef(true);
  useEffect(
    () => () => {
      mounted.current = false;
    },
    [],
  );

  // Settles in the same tick as fn's promise (no extra awaits), as the
  // hand-written handlers it replaces did.
  const run = (key: string, fn: () => Promise<unknown>, fallback: string): Promise<void> => {
    if (!mounted.current) return Promise.resolve();
    const entry = { key };
    setFlying((f) => [...f, entry]);
    setError(null);
    const settle = () => setFlying((f) => f.filter((x) => x !== entry));
    return fn().then(
      () => {
        if (mounted.current) settle();
      },
      (e: unknown) => {
        if (!mounted.current) return;
        settle();
        setError(errorCopy(e, fallback));
      },
    );
  };
  const pending = flying.length > 0 ? flying[flying.length - 1].key : null;
  const isPending = (key: string) => flying.some((x) => x.key === key);
  return { pending, isPending, error, run };
}
