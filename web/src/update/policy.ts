// When a waiting update may be applied: a pure rule over a snapshot of the page.

/** How long the user must have left the page alone before an update applies. */
export const IDLE_MS = 2_000;

export interface ApplyInputs {
  /** A fresh launch or resume: the user has not done anything yet. */
  fresh: boolean;
  /**
   * The composer has focus and that means typing: on touch devices the
   * keyboard is up. (On desktop the composer is autofocused, so the caller
   * passes false there.)
   */
  composerFocused: boolean;
  /** The composer holds a draft (whitespace aside). */
  composerText: boolean;
  /** A reply is streaming in. */
  streaming: boolean;
  /** Milliseconds since the user's last input. */
  idleMs: number;
}

/**
 * Right away on a fresh launch or resume (the draft is saved and restored);
 * otherwise only when the user is idle with an empty, unfocused composer and
 * no reply streaming.
 */
export function shouldApply(s: ApplyInputs): boolean {
  if (s.fresh) return true;
  return !s.composerFocused && !s.composerText && !s.streaming && s.idleMs >= IDLE_MS;
}
