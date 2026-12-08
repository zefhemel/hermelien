// A button's request to the server: which one is in flight and why the last
// one failed, in the copy the user sees (copy.ts). Safe to settle after the
// component has gone: nothing is set then.

import { useEffect, useRef, useState } from "preact/hooks";
import { errorCopy } from "./copy";

export interface Action {
  /** The key of the action in flight, if any. */
  pending: string | null;
  /** Why the last action failed, until the next one starts. */
  error: string | null;
  /** Runs fn under key; a failure shows errorCopy(e, fallback). Never rejects. */
  run(key: string, fn: () => Promise<unknown>, fallback: string): Promise<void>;
}

export function useAction(): Action {
  const [pending, setPending] = useState<string | null>(null);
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
    setPending(key);
    setError(null);
    // A newer action keeps its own pending key.
    const settle = () => setPending((p) => (p === key ? null : p));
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
  return { pending, error, run };
}
